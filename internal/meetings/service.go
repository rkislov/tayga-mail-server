package meetings

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/meetingmedia"
	"github.com/tayga/tms/internal/storage"
)

const (
	Capacity     = meetingmedia.StageSize
	MaxOfferSize = meetingmedia.MaxOfferSize
	roomLifetime = 2 * time.Hour
	roomIdle     = 5 * time.Minute
	memberLease  = 30 * time.Second
)

var (
	ErrNotFound       = errors.New("meeting not found")
	ErrFull           = errors.New("meeting is full")
	ErrLimit          = errors.New("meeting limit reached")
	ErrConflict       = errors.New("meeting session already active")
	ErrInvalid        = errors.New("invalid meeting request")
	ErrUnavailable    = errors.New("meeting service unavailable")
	ErrGuestAdmission = errors.New("guest admission required")
	ErrLobbyDecided   = errors.New("guest admission was already decided")
	ErrLobbyExpired   = errors.New("guest admission request expired")
)

type Account struct {
	TenantID, UserID, Name, Email string
	GuestInvite                   string
}

type CreateOptions struct {
	Title    string   `json:"title"`
	Webinar  bool     `json:"webinar"`
	Speakers []string `json:"speakers"`
}

type Room struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	Expires      time.Time `json:"expires_at"`
	Participants int       `json:"participants"`
	Capacity     int       `json:"capacity"`
	StageSize    int       `json:"stage_size"`
	Webinar      bool      `json:"webinar"`
}

type MediaState struct {
	Mic    bool `json:"mic"`
	Camera bool `json:"camera"`
	Screen bool `json:"screen"`
}

type Participant struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Slot  int    `json:"slot"`
	Guest bool   `json:"guest,omitempty"`
	MediaState
}

type ICEServer struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username"`
	Credential string   `json:"credential"`
}

type Join struct {
	Session           string      `json:"session"`
	Slot              int         `json:"slot"`
	Room              Room        `json:"room"`
	ICEServers        []ICEServer `json:"ice_servers,omitempty"`
	CanModerateGuests bool        `json:"can_moderate_guests,omitempty"`
}

type State struct {
	Room          Room           `json:"room"`
	Participants  []Participant  `json:"participants"`
	WaitingGuests []WaitingGuest `json:"waiting_guests,omitempty"`
}

type meetingRoom struct {
	id, title, tenant, owner string
	expires, emptySince      time.Time
	members                  map[string]*member
	byUser                   map[string]*member
	lobby                    map[string]*lobbyEntry
	speakers                 map[string]int
	slots                    [Capacity]*member
	mediaSlots               int
	ready                    int
	stage                    *mediaNode
	reserved                 bool
	webinar                  bool
}

type mediaNode struct {
	client                   meetingmedia.Client
	capacity, used, reserved int
	unavailableUntil         time.Time
}

type member struct {
	id, user, name     string
	slot               int
	expires            time.Time
	cancel             context.CancelFunc
	ctx                context.Context
	node               *mediaNode
	negotiating, ready bool
	guestInvite        string
	state              MediaState
}

type Service struct {
	mu           sync.Mutex
	rooms        map[string]*meetingRoom
	nodes        []*mediaNode
	roomCapacity int
	http         *http.Client
	turnURLs     []string
	turnSecret   []byte
	ctx          context.Context
	cancel       context.CancelFunc
	done         chan struct{}
}

func Start(ctx context.Context, cfg config.MeetingsConfig) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	token := os.Getenv(cfg.MediaTokenEnv)
	if len(token) < 32 || len(token) > 256 {
		return nil, fmt.Errorf("meetings media variable %s must contain a 32–256 byte token", cfg.MediaTokenEnv)
	}
	var turnSecret []byte
	if cfg.TURNSecretEnv != "" {
		turnSecret = []byte(os.Getenv(cfg.TURNSecretEnv))
		if len(turnSecret) == 0 {
			return nil, fmt.Errorf("meetings TURN variable %s is empty", cfg.TURNSecretEnv)
		}
	}
	client, err := meetingmedia.HTTPClient(cfg.MediaCAFile)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	s := &Service{rooms: make(map[string]*meetingRoom), http: client, turnURLs: slices.Clone(cfg.TURNURLs),
		turnSecret: turnSecret, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	for _, node := range cfg.Nodes {
		s.roomCapacity = max(s.roomCapacity, min(Capacity, node.Capacity))
		s.nodes = append(s.nodes, &mediaNode{client: meetingmedia.Client{Origin: node.URL, Token: token, HTTP: client}, capacity: node.Capacity})
	}
	go s.maintain()
	return s, nil
}

func (s *Service) Close() { s.cancel(); <-s.done }

func (s *Service) Create(account Account, input CreateOptions) (Room, error) {
	return s.create(account, storage.NewID(), input)
}

// EnsureRoom restores media state on demand for an already authorized VKS room.
func (s *Service) EnsureRoom(owner Account, id string, input CreateOptions) (Room, error) {
	return s.create(owner, id, input)
}

func (s *Service) create(account Account, id string, input CreateOptions) (Room, error) {
	title := strings.TrimSpace(input.Title)
	if title == "" || !utf8.ValidString(title) || len(title) > 240 || strings.ContainsFunc(title, unicode.IsControl) ||
		len(input.Speakers) > meetingmedia.WebinarStageSize-1 || (!input.Webinar && len(input.Speakers) > 0) {
		return Room{}, ErrInvalid
	}
	speakers := make(map[string]int, len(input.Speakers))
	for _, email := range input.Speakers {
		email = strings.ToLower(strings.TrimSpace(email))
		parsed, err := mail.ParseAddress(email)
		if err != nil || parsed.Address != email || email == strings.ToLower(account.Email) {
			return Room{}, ErrInvalid
		}
		if _, ok := speakers[email]; ok {
			return Room{}, ErrInvalid
		}
		speakers[email] = 1 + len(speakers)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return Room{}, ErrUnavailable
	}
	if existing := s.rooms[id]; existing != nil {
		if existing.tenant != account.TenantID || existing.owner != account.UserID {
			return Room{}, ErrNotFound
		}
		if time.Now().Before(existing.expires) {
			return existing.view(), nil
		}
		for _, member := range existing.members {
			s.detach(existing, member, time.Now())
		}
		delete(s.rooms, id)
	}
	if len(s.rooms) >= 1024 {
		return Room{}, ErrLimit
	}
	own, tenant := 0, 0
	for _, room := range s.rooms {
		if room.tenant == account.TenantID {
			tenant++
			if room.owner == account.UserID {
				own++
			}
		}
	}
	if own >= 4 || tenant >= 256 {
		return Room{}, ErrLimit
	}
	mediaSlots := s.roomCapacity
	if input.Webinar {
		mediaSlots = meetingmedia.WebinarStageSize
	}
	now := time.Now()
	room := &meetingRoom{id: id, title: title, tenant: account.TenantID, owner: account.UserID, mediaSlots: mediaSlots,
		expires: now.Add(roomLifetime), emptySince: now, members: make(map[string]*member), byUser: make(map[string]*member), webinar: input.Webinar, speakers: speakers}
	s.rooms[room.id] = room
	return room.view(), nil
}

func (s *Service) List(account Account) []Room {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	result := []Room{}
	for _, r := range s.rooms {
		if r.tenant == account.TenantID && r.owner == account.UserID && now.Before(r.expires) {
			result = append(result, r.view())
		}
	}
	slices.SortFunc(result, func(a, b Room) int { return b.Expires.Compare(a.Expires) })
	return result
}

func (s *Service) Room(account Account, id string) (Room, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.room(account, id)
	if r == nil {
		return Room{}, ErrNotFound
	}
	return r.view(), nil
}

func (s *Service) Join(account Account, id string) (Join, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return Join{}, ErrUnavailable
	}
	r := s.room(account, id)
	if r == nil {
		return Join{}, ErrNotFound
	}
	if r.byUser[account.UserID] != nil {
		return Join{}, ErrConflict
	}
	if account.GuestInvite != "" {
		entry := r.guestEntry(account, time.Now())
		if entry == nil || entry.status != LobbyAdmitted {
			return Join{}, ErrGuestAdmission
		}
		account.Name = entry.Name
	}
	if len(r.members) >= r.capacity() {
		return Join{}, ErrFull
	}
	slot := -1
	if r.webinar {
		if r.owner == account.UserID {
			slot = 0
		} else if speaker, ok := r.speakers[strings.ToLower(account.Email)]; ok {
			slot = speaker
		}
	} else {
		for i, occupant := range r.slots[:r.mediaSlots] {
			if occupant == nil {
				slot = i
				break
			}
		}
	}
	if slot >= 0 && r.slots[slot] != nil {
		return Join{}, ErrConflict
	}
	reserve := r.stageSize()
	if r.stage == nil {
		stage := s.selectNode(reserve)
		if stage == nil {
			return Join{}, ErrLimit
		}
		r.stage = stage
	}
	newReservation := !r.reserved
	if newReservation {
		if r.stage.used+r.stage.reserved+reserve > r.stage.capacity || time.Now().Before(r.stage.unavailableUntil) {
			return Join{}, ErrLimit
		}
		r.stage.reserved += reserve
		r.reserved = true
	}
	node := r.stage
	if slot < 0 {
		node = s.selectNode(1)
		if node == nil {
			if newReservation {
				r.stage.reserved -= reserve
				r.reserved = false
			}
			return Join{}, ErrLimit
		}
		node.used++
	}
	ctx, cancel := context.WithCancel(s.ctx)
	p := &member{id: storage.NewID(), user: account.UserID, name: account.Name, guestInvite: account.GuestInvite, slot: slot, expires: time.Now().Add(memberLease), ctx: ctx, cancel: cancel, node: node}
	r.members[p.id], r.byUser[p.user] = p, p
	if account.GuestInvite != "" {
		delete(r.lobby, account.UserID)
	}
	if slot >= 0 {
		r.slots[slot] = p
	}
	return Join{Session: p.id, Slot: slot, Room: r.view(), ICEServers: s.iceServers(r, p)}, nil
}

func (s *Service) selectNode(cost int) *mediaNode {
	var best *mediaNode
	for _, n := range s.nodes {
		load := n.used + n.reserved
		if load+cost > n.capacity || time.Now().Before(n.unavailableUntil) {
			continue
		}
		if best == nil || load*best.capacity < (best.used+best.reserved)*n.capacity {
			best = n
		}
	}
	return best
}

func (s *Service) Negotiate(ctx context.Context, account Account, id, session, offer string) (string, error) {
	if len(offer) == 0 || len(offer) > MaxOfferSize {
		return "", ErrInvalid
	}
	s.mu.Lock()
	r := s.room(account, id)
	p := r.member(account, session)
	if p == nil {
		s.mu.Unlock()
		return "", ErrNotFound
	}
	if p.negotiating || p.ready {
		s.mu.Unlock()
		return "", ErrConflict
	}
	p.negotiating = true
	upstream := ""
	if p.node != r.stage {
		upstream = r.stage.client.Origin
	}
	s.mu.Unlock()
	setup, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	stop := context.AfterFunc(p.ctx, cancel)
	defer stop()
	answer, err := p.node.client.Connect(setup, id, session, meetingmedia.Offer{SDP: offer, Slot: p.slot, StageSize: r.mediaSlots, Upstream: upstream})
	s.mu.Lock()
	if err == nil && setup.Err() == nil && r.members[p.id] == p && time.Now().Before(r.expires) {
		p.negotiating, p.ready, p.expires = false, true, time.Now().Add(memberLease)
		r.ready++
		s.mu.Unlock()
		return answer, nil
	}
	if errors.Is(err, meetingmedia.ErrUnavailable) && setup.Err() == nil {
		p.node.unavailableUntil = time.Now().Add(5 * time.Second)
	}
	s.detach(r, p, time.Now())
	s.mu.Unlock()
	s.release(r.id, p)
	if errors.Is(err, meetingmedia.ErrInvalid) {
		return "", ErrInvalid
	}
	if errors.Is(err, meetingmedia.ErrCapacity) {
		return "", ErrLimit
	}
	if errors.Is(err, meetingmedia.ErrConflict) {
		return "", ErrConflict
	}
	return "", ErrUnavailable
}

func (s *Service) State(ctx context.Context, account Account, id, session string, input MediaState) (State, error) {
	s.mu.Lock()
	r := s.room(account, id)
	p := r.member(account, session)
	if p == nil || !p.ready {
		s.mu.Unlock()
		return State{}, ErrNotFound
	}
	s.mu.Unlock()
	call, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := p.node.client.Call(call, http.MethodPut, id+"/peers/"+session, nil, nil)
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.members[p.id] != p || errors.Is(err, meetingmedia.ErrNotFound) {
		s.detach(r, p, time.Now())
		return State{}, ErrNotFound
	}
	if err != nil {
		return State{}, ErrUnavailable
	}
	p.expires = time.Now().Add(memberLease)
	if p.slot >= 0 {
		p.state = input
	}
	result := State{Room: r.view(), Participants: []Participant{}}
	if account.UserID == r.owner {
		result.WaitingGuests = r.waitingGuests(time.Now())
	}
	for _, other := range r.slots[:r.mediaSlots] {
		if other != nil && other.ready {
			result.Participants = append(result.Participants, Participant{ID: other.id, Name: other.name, Slot: other.slot, Guest: other.guestInvite != "", MediaState: other.state})
		}
	}
	return result, nil
}

func (s *Service) Leave(account Account, id, session string) error {
	s.mu.Lock()
	r := s.room(account, id)
	p := r.member(account, session)
	if p == nil {
		s.mu.Unlock()
		return ErrNotFound
	}
	s.detach(r, p, time.Now())
	s.mu.Unlock()
	s.release(r.id, p)
	return nil
}

// RevokeGuests clears requests and disconnects participants using one invitation.
func (s *Service) RevokeGuests(tenantID, roomID, invite string) {
	if invite == "" {
		return
	}
	s.mu.Lock()
	var removed []*member
	if room := s.rooms[roomID]; room != nil && room.tenant == tenantID {
		for id, entry := range room.lobby {
			if entry.invite == invite {
				delete(room.lobby, id)
			}
		}
		for _, p := range room.members {
			if p.guestInvite == invite {
				s.detach(room, p, time.Now())
				removed = append(removed, p)
			}
		}
	}
	s.mu.Unlock()
	for _, p := range removed {
		go s.release(roomID, p)
	}
}

// These lookups and detach require the service lock.
func (s *Service) room(account Account, id string) *meetingRoom {
	if room := s.rooms[id]; room != nil && room.tenant == account.TenantID && time.Now().Before(room.expires) {
		return room
	}
	return nil
}

func (r *meetingRoom) member(account Account, id string) *member {
	if r != nil {
		if p := r.members[id]; p != nil && p.user == account.UserID && time.Now().Before(p.expires) {
			return p
		}
	}
	return nil
}

func (r *meetingRoom) capacity() int {
	if r.webinar {
		return meetingmedia.MaxAudience
	}
	return r.mediaSlots
}

func (r *meetingRoom) stageSize() int {
	if r.webinar {
		return len(r.speakers) + 1
	}
	return r.mediaSlots
}

func (r *meetingRoom) view() Room {
	return Room{ID: r.id, Title: r.title, Expires: r.expires, Participants: r.ready, Capacity: r.capacity(), StageSize: r.mediaSlots, Webinar: r.webinar}
}

func (s *Service) iceServers(r *meetingRoom, p *member) []ICEServer {
	if len(s.turnURLs) == 0 {
		return nil
	}
	username := strconv.FormatInt(r.expires.Unix(), 10) + ":" + p.id
	mac := hmac.New(sha1.New, s.turnSecret)
	mac.Write([]byte(username))
	return []ICEServer{{URLs: slices.Clone(s.turnURLs), Username: username, Credential: base64.StdEncoding.EncodeToString(mac.Sum(nil))}}
}

func (s *Service) detach(r *meetingRoom, p *member, now time.Time) {
	if r.members[p.id] != p {
		return
	}
	delete(r.members, p.id)
	delete(r.byUser, p.user)
	if p.ready {
		r.ready--
	}
	if p.slot >= 0 {
		r.slots[p.slot] = nil
	} else {
		p.node.used--
	}
	if len(r.members) == 0 {
		r.emptySince = now
		if r.reserved {
			r.stage.reserved -= r.stageSize()
			r.reserved = false
		}
	}
	p.cancel()
}

func (s *Service) release(id string, p *member) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = p.node.client.Call(ctx, http.MethodDelete, id+"/peers/"+p.id, nil, nil)
}

func (s *Service) maintain() {
	defer close(s.done)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			s.reap(time.Now(), true)
			s.http.CloseIdleConnections()
			return
		case now := <-ticker.C:
			s.reap(now, false)
		}
	}
}

func (s *Service) reap(now time.Time, shutdown bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Media nodes expire peers independently when Tayga stops refreshing their leases.
	for id, r := range s.rooms {
		expired := shutdown || !now.Before(r.expires)
		for _, p := range r.members {
			if expired || !now.Before(p.expires) {
				s.detach(r, p, now)
			}
		}
		r.pruneLobby(now)
		if expired || len(r.members) == 0 && len(r.lobby) == 0 && !now.Before(r.emptySince.Add(roomIdle)) {
			delete(s.rooms, id)
		}
	}
}
