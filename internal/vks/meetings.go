package vks

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tayga/tms/internal/calutil"
	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/meetingmedia"
	"github.com/tayga/tms/internal/storage"
)

type Meeting struct {
	Provider          Provider  `json:"provider,omitempty"`
	KonturURL         string    `json:"kontur_url,omitempty"`
	ChannelID         string    `json:"channel_id,omitempty"`
	Room              string    `json:"room"`
	Title             string    `json:"title"`
	TenantID          string    `json:"tenant_id"`
	DomainID          string    `json:"domain_id"`
	OwnerID           string    `json:"owner_id"`
	Participants      []string  `json:"participants"`
	Webinar           bool      `json:"webinar,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
	GuestCount        int       `json:"guest_count,omitempty"`
	calendarAttendees []calutil.Attendee
	guestPINActive    bool
}
type Meetings struct {
	Store  storage.Driver
	Policy Effective
	// Only the coordinator sets this, after authentication. An empty value
	// preserves the ordinary create semantics on standalone installations.
	CreateKey string
	// Set only for explicit email invitations on a provider with a waiting room.
	GuestLink func(room string) (link, hash string)
}

var ErrMeetingCreateConflict = errors.New("meeting creation key already used with different parameters")

func (v Meeting) Backend() Provider {
	if v.Provider == "" {
		return ProviderJitsi
	}
	return v.Provider
}

func (m Meetings) Get(ctx context.Context, room string) (Meeting, error) {
	var v Meeting
	if len(room) != 36 || !strings.HasPrefix(room, "tms-") {
		return v, storage.ErrNotFound
	}
	raw, ok, err := m.Store.GetSetting(ctx, "vks.meeting:"+room)
	if err != nil {
		return v, err
	}
	if !ok || raw == "" {
		meeting, err := m.Store.GetCalendarVideoMeeting(ctx, room)
		if err != nil {
			return v, err
		}
		return m.CalendarMeeting(ctx, meeting)
	}
	var record guestRoomRecord
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		return v, err
	}
	v = record.Meeting
	v.guestPINActive = record.PIN.active(time.Now()) && v.SupportsGuestPIN()
	return v, nil
}
func (v Meeting) Allows(u *storage.User) bool {
	if v.ChannelID != "" || u == nil || !u.Enabled || u.TenantID != v.TenantID || u.DomainID != v.DomainID {
		return false
	}
	if v.Webinar || u.ID == v.OwnerID {
		return true
	}
	for _, id := range v.Participants {
		if id == u.ID {
			return true
		}
	}
	return false
}

func (m Meetings) CalendarMeeting(ctx context.Context, meeting storage.CalendarVideoMeeting) (Meeting, error) {
	event, err := m.Store.GetCalendarObjectByID(ctx, meeting.EventID)
	if err != nil {
		return Meeting{}, err
	}
	return m.CalendarMeetingFromEvent(ctx, meeting, event)
}

func (m Meetings) CalendarMeetingFromEvent(ctx context.Context, meeting storage.CalendarVideoMeeting, event *storage.CalendarObject) (Meeting, error) {
	var out Meeting
	owner, err := m.Store.GetUserByID(ctx, meeting.OrganizerID)
	if err != nil {
		return out, err
	}
	p, _ := calutil.ParseICS(event.Data)
	title := strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, p.Summary)), " ")
	if len(title) > 240 {
		limit := 240
		for !utf8.RuneStart(title[limit]) {
			limit--
		}
		title = strings.TrimSpace(title[:limit])
	}
	if !owner.Enabled || owner.AuthSource == "resource" || !strings.EqualFold(p.Organizer.Email, owner.Email) ||
		title == "" || strings.EqualFold(p.Status, "CANCELLED") {
		return out, storage.ErrNotFound
	}
	return Meeting{
		Provider: ProviderSFU, Room: meeting.Room, Title: title, TenantID: owner.TenantID, DomainID: owner.DomainID,
		OwnerID: owner.ID, CreatedAt: meeting.CreatedAt, Participants: []string{},
		calendarAttendees: append([]calutil.Attendee{}, p.Attendees...),
	}, nil
}
func (v Meeting) IsCalendar() bool {
	return v.calendarAttendees != nil
}

func (m Meetings) Create(ctx context.Context, u *storage.User, title string, participants []string) (Meeting, error) {
	return m.CreateWithWebinar(ctx, u, title, participants, false)
}

func (m Meetings) CreateWithWebinar(ctx context.Context, u *storage.User, title string, participants []string, webinar bool) (Meeting, error) {
	var out Meeting
	if u == nil || !u.Enabled || u.TenantID == "" || u.DomainID == "" {
		return out, errors.New("authenticated domain identity required")
	}
	title = strings.TrimSpace(title)
	maxInvites := 100
	if m.Policy.Provider == ProviderGomon {
		maxInvites = 499
	}
	if m.Policy.Provider == ProviderSFU && !webinar {
		maxInvites = meetingmedia.MaxStageSize - 1
	}
	if strings.ContainsFunc(title, unicode.IsControl) || len(title) == 0 || len(title) > 240 || len(participants) > maxInvites {
		return out, errors.New("invalid meeting title or participant count")
	}
	if webinar && m.Policy.Provider != ProviderSFU {
		return out, errors.New("a Tayga webinar supports up to five invited presenters")
	}
	guests := guestBatch{sender: u}
	ids := []string{}
	seen := map[string]bool{u.ID: true}
	for _, id := range participants {
		id = strings.TrimSpace(id)
		if seen[id] {
			continue
		}
		var p *storage.User
		var err error
		if strings.Contains(id, "@") {
			if m.GuestLink != nil && m.Policy.Provider == ProviderSFU {
				var guest guestTarget
				p, guest, err = m.resolveEmail(ctx, u, id)
				if err != nil {
					return out, err
				}
				if p == nil {
					key := "addr:" + guest.Address
					if guest.UserID != "" {
						key = "user:" + guest.UserID
					}
					if !seen[key] {
						guests.targets = append(guests.targets, guest)
						seen[key] = true
					}
					continue
				}
			} else {
				p, err = m.Store.GetUserByEmail(ctx, strings.ToLower(id))
			}
		} else {
			p, err = m.Store.GetUserByID(ctx, id)
		}
		if err != nil || p == nil || !p.Enabled || p.AuthSource == "resource" || p.TenantID != u.TenantID || p.DomainID != u.DomainID {
			return out, errors.New("participant must be an active user of this domain")
		}
		if seen[p.ID] {
			continue
		}
		seen[p.ID] = true
		ids = append(ids, p.ID)
	}
	if webinar && len(ids) > meetingmedia.WebinarStageSize-1 {
		return out, errors.New("a Tayga webinar supports up to five invited presenters")
	}
	return m.save(ctx, guests, Meeting{GuestCount: len(guests.targets), Title: title, TenantID: u.TenantID, DomainID: u.DomainID, OwnerID: u.ID, Participants: ids, Webinar: webinar})
}

func (m Meetings) save(ctx context.Context, guests guestBatch, meeting Meeting) (Meeting, error) {
	meeting.Provider = m.Policy.Provider
	if meeting.Provider == ProviderKontur {
		space, err := KonturSpace(m.Policy.KonturURL)
		if err != nil {
			return Meeting{}, err
		}
		meeting.KonturURL = space
	}
	data := make([]byte, 16)
	if _, err := rand.Read(data); err != nil {
		return Meeting{}, err
	}
	meeting.Room = "tms-" + hex.EncodeToString(data)
	meeting.CreatedAt = time.Now().UTC()
	record := guestRoomRecord{Meeting: meeting}
	if len(guests.targets) > 0 {
		record.GuestExpiresAt = meeting.CreatedAt.Add(GuestLifetime)
		guests.link, record.GuestHash = m.GuestLink(meeting.Room)
		if guests.link == "" || record.GuestHash == "" {
			return Meeting{}, ErrInvitationUnavailable
		}
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return Meeting{}, err
	}
	if m.CreateKey != "" || len(guests.targets) > 0 {
		result, err := m.createOnce(ctx, meeting, raw, guests)
		if err != nil && len(guests.targets) > 0 && !errors.Is(err, ErrMeetingCreateConflict) {
			return Meeting{}, ErrInvitationUnavailable
		}
		return result, err
	}
	if err = m.Store.PutSetting(ctx, "vks.meeting:"+meeting.Room, string(raw)); err != nil {
		return Meeting{}, err
	}
	return meeting, nil
}

// Commit the request identity and metadata together. A lost HTTP response
// must not generate a second permanent link on the next coordinator.
func (m Meetings) createOnce(ctx context.Context, meeting Meeting, raw []byte, guests guestBatch) (Meeting, error) {
	tx, err := m.Store.DB().BeginTx(ctx, nil)
	if err != nil {
		return Meeting{}, err
	}
	defer tx.Rollback()
	insert := true
	var request, payload [sha256.Size]byte
	if m.CreateKey != "" {
		request = sha256.Sum256([]byte(meeting.TenantID + "\x00" + meeting.DomainID + "\x00" + meeting.OwnerID + "\x00" + m.CreateKey))
		params := meeting
		params.CreatedAt, params.Room = time.Time{}, ""
		wire, err := json.Marshal(params)
		if err != nil {
			return Meeting{}, err
		}
		if len(guests.targets) > 0 {
			recipients, err := json.Marshal(guests.targets)
			if err != nil {
				return Meeting{}, err
			}
			wire = append(wire, recipients...)
		}
		payload = sha256.Sum256(wire)
		row, err := tx.ExecContext(ctx, `INSERT INTO dynamic_cluster_meeting_creates(request_hash,payload_hash,room_name)
 VALUES($1,$2,$3) ON CONFLICT(request_hash) DO NOTHING`, request[:], payload[:], meeting.Room)
		if err != nil {
			return Meeting{}, err
		}
		n, err := row.RowsAffected()
		if err != nil {
			return Meeting{}, err
		}
		insert = n == 1
	}
	if insert {
		_, err = tx.ExecContext(ctx, `INSERT INTO settings(key,value,updated_at) VALUES($1,$2,$3)`, "vks.meeting:"+meeting.Room, string(raw), meeting.CreatedAt)
		if err != nil {
			return Meeting{}, err
		}
		if err = guests.enqueue(ctx, tx, meeting); err != nil {
			return Meeting{}, err
		}
	} else {
		var same bool
		var saved string
		err = tx.QueryRowContext(ctx, `SELECT c.payload_hash=$2,s.value FROM dynamic_cluster_meeting_creates c
 JOIN settings s ON s.key='vks.meeting:'||c.room_name WHERE c.request_hash=$1`, request[:], payload[:]).Scan(&same, &saved)
		if err != nil {
			return Meeting{}, err
		}
		var old Meeting
		if !same || json.Unmarshal([]byte(saved), &old) != nil || old.TenantID != meeting.TenantID || old.OwnerID != meeting.OwnerID || old.DomainID != meeting.DomainID {
			return Meeting{}, ErrMeetingCreateConflict
		}
		meeting = old
	}
	return meeting, tx.Commit()
}

func (m Meetings) CreateForChannel(ctx context.Context, u *storage.User, channelID string) (Meeting, error) {
	c, err := chat.New(m.Store).Channel(ctx, u, channelID)
	if err != nil {
		return Meeting{}, err
	}
	title := c.DisplayName
	if title == "" {
		title = "Звонок в личном чате"
	}
	return m.save(ctx, guestBatch{}, Meeting{ChannelID: c.ID, Title: title, TenantID: u.TenantID, DomainID: u.DomainID, OwnerID: u.ID, Participants: []string{}})
}

func (m Meetings) CanJoin(ctx context.Context, meeting Meeting, u *storage.User) bool {
	if meeting.calendarAttendees != nil {
		if meeting.Allows(u) {
			return true
		}
		if u == nil || !u.Enabled || u.TenantID != meeting.TenantID || u.DomainID != meeting.DomainID {
			return false
		}
		for _, attendee := range meeting.calendarAttendees {
			if strings.EqualFold(attendee.CUType, "RESOURCE") || strings.EqualFold(attendee.PartStat, "DECLINED") {
				continue
			}
			if strings.EqualFold(attendee.Email, u.Email) {
				return true
			}
			if alias, err := m.Store.ResolveRecipient(ctx, attendee.Email); err == nil && alias.ID == u.ID {
				return true
			}
		}
		return false
	}
	if meeting.ChannelID == "" {
		return meeting.Allows(u)
	}
	if u == nil || !u.Enabled || u.TenantID != meeting.TenantID || time.Since(meeting.CreatedAt) >= 12*time.Hour {
		return false
	}
	_, err := chat.New(m.Store).Channel(ctx, u, meeting.ChannelID)
	return err == nil
}

func LoadSigningKey(path string) (*rsa.PrivateKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b, _ := pem.Decode(raw)
	if b == nil {
		return nil, errors.New("invalid VKS signing key")
	}
	var key *rsa.PrivateKey
	if b.Type == "RSA PRIVATE KEY" {
		key, err = x509.ParsePKCS1PrivateKey(b.Bytes)
	} else {
		var parsed any
		parsed, err = x509.ParsePKCS8PrivateKey(b.Bytes)
		if err == nil {
			var ok bool
			key, ok = parsed.(*rsa.PrivateKey)
			if !ok {
				return nil, errors.New("VKS requires RSA signing key")
			}
		}
	}
	if err != nil {
		return nil, err
	}
	if key.N.BitLen() < 2048 {
		return nil, errors.New("VKS RSA key must be at least 2048 bits")
	}
	return key, key.Validate()
}
func PublicKeyPEM(key *rsa.PrivateKey) ([]byte, error) {
	raw, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: raw}), nil
}
func KeyFilename(kid string) string {
	sum := sha256.Sum256([]byte(kid))
	return hex.EncodeToString(sum[:]) + ".pem"
}

// JoinToken is bound to one exact room and participant; callers must enforce
// current domain policy before issuance. No wildcard room or guest tokens.
func JoinToken(key *rsa.PrivateKey, kid, subject string, meeting Meeting, u *storage.User, now time.Time) (string, error) {
	if !meeting.Allows(u) {
		return "", errors.New("meeting access denied")
	}
	return signJoinToken(key, kid, subject, meeting, u, now)
}

func (m Meetings) JoinToken(ctx context.Context, key *rsa.PrivateKey, kid, subject string, meeting Meeting, u *storage.User, now time.Time) (string, error) {
	if !m.CanJoin(ctx, meeting, u) {
		return "", errors.New("meeting access denied")
	}
	return signJoinToken(key, kid, subject, meeting, u, now)
}

func signJoinToken(key *rsa.PrivateKey, kid, subject string, meeting Meeting, u *storage.User, now time.Time) (string, error) {
	if meeting.Backend() != ProviderJitsi || kid == "" || subject == "" {
		return "", errors.New("invalid conference signing configuration")
	}
	affiliation := "member"
	if u.ID == meeting.OwnerID {
		affiliation = "owner"
	}
	header, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": kid})
	claims, _ := json.Marshal(map[string]any{"iss": "tms", "aud": "tms", "sub": subject, "room": meeting.Room, "iat": now.Unix(), "nbf": now.Add(-30 * time.Second).Unix(), "exp": now.Add(30 * time.Minute).Unix(), "context": map[string]any{"user": map[string]any{"id": u.ID, "name": u.DisplayName, "email": u.Email, "affiliation": affiliation, "moderator": u.ID == meeting.OwnerID}}})
	signing := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(claims)
	hash := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hash[:])
	if err != nil {
		return "", err
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// VerifyJoinToken validates the exact JWT contract issued by TMS before a focus
// allocation. The caller must additionally recheck the stored meeting and user.
func VerifyJoinToken(key *rsa.PublicKey, kid, subject, token string, now time.Time) (string, string, error) {
	denied := errors.New("invalid conference token")
	if len(token) > 16384 {
		return "", "", denied
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", "", denied
	}
	decode := func(part string, out any) error {
		raw, e := base64.RawURLEncoding.DecodeString(part)
		if e != nil {
			return e
		}
		return json.Unmarshal(raw, out)
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if decode(parts[0], &header) != nil || header.Alg != "RS256" || header.Kid != kid {
		return "", "", denied
	}
	sig, e := base64.RawURLEncoding.DecodeString(parts[2])
	if e != nil {
		return "", "", denied
	}
	hash := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, hash[:], sig) != nil {
		return "", "", denied
	}
	var claims struct {
		Issuer    string `json:"iss"`
		Audience  string `json:"aud"`
		Subject   string `json:"sub"`
		Room      string `json:"room"`
		Expires   int64  `json:"exp"`
		NotBefore int64  `json:"nbf"`
		Context   struct {
			User struct {
				ID string `json:"id"`
			} `json:"user"`
		} `json:"context"`
	}
	if decode(parts[1], &claims) != nil || claims.Issuer != "tms" || claims.Audience != "tms" || claims.Subject != subject || claims.Expires <= now.Unix() || claims.NotBefore > now.Unix() || claims.Room == "" || claims.Room == "*" || claims.Context.User.ID == "" {
		return "", "", denied
	}
	return claims.Room, claims.Context.User.ID, nil
}
