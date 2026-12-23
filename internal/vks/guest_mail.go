package vks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/mail"
	"strings"
	"time"
	"unicode"

	"github.com/tayga/tms/internal/mailcompose"
	"github.com/tayga/tms/internal/storage"
)

var ErrInvitationUnavailable = errors.New("guest invitations unavailable")

// Guest rooms use the existing waiting room and have no cross-domain ACLs.
// Only the durable record includes the verifier, never the meeting list.
const GuestLifetime = 2 * time.Hour
const InvitationOrigin = `{"source":"vks_invitation"}`

type guestRoomRecord struct {
	Meeting
	GuestHash string `json:"guest_token_hash,omitempty"`
}

func (m Meetings) GuestRoom(ctx context.Context, room string) (Meeting, string, error) {
	raw, ok, err := m.Store.GetSetting(ctx, "vks.meeting:"+room)
	if err != nil {
		return Meeting{}, "", err
	}
	var saved guestRoomRecord
	if !ok || json.Unmarshal([]byte(raw), &saved) != nil || saved.Room != room || saved.GuestHash == "" || saved.GuestCount <= 0 ||
		saved.Backend() != ProviderSFU || saved.ChannelID != "" || saved.CreatedAt.IsZero() {
		return Meeting{}, "", storage.ErrNotFound
	}
	return saved.Meeting, saved.GuestHash, nil
}

func (v Meeting) CanModerateGuests(id string) bool {
	return id != "" && id == v.OwnerID && (v.IsCalendar() || v.GuestCount > 0)
}

type guestTarget struct{ Address, UserID string }
type guestBatch struct {
	sender  *storage.User
	targets []guestTarget
	link    string
}

// Accept only an individual mailbox. A miss in a locally hosted domain
// cannot fall back to external SMTP, even when the local account is disabled.
func (m Meetings) resolveEmail(ctx context.Context, owner *storage.User, input string) (*storage.User, guestTarget, error) {
	invalid := errors.New("invalid meeting email")
	addr, err := mail.ParseAddress(input)
	if err != nil || addr.Address != input || len(input) > 254 || strings.ContainsFunc(input, unicode.IsControl) ||
		strings.Count(input, "@") != 1 || strings.ContainsAny(input, " <>\t,;") {
		return nil, guestTarget{}, invalid
	}
	email := strings.ToLower(input)
	p, err := m.Store.ResolveRecipient(ctx, email)
	if err == nil {
		if p == nil || !p.Enabled || p.AuthSource == "resource" {
			return nil, guestTarget{}, invalid
		}
		if p.DomainID == owner.DomainID && p.TenantID == owner.TenantID {
			return p, guestTarget{}, nil
		}
		return nil, guestTarget{email, p.ID}, nil
	}
	if !errors.Is(err, storage.ErrNotFound) {
		return nil, guestTarget{}, ErrInvitationUnavailable
	}
	domain := storage.DomainOfEmail(email)
	if _, err = m.Store.ResolveMailDomain(ctx, domain); err == nil {
		return nil, guestTarget{}, errors.New("local recipient not found")
	}
	if !errors.Is(err, storage.ErrNotFound) {
		return nil, guestTarget{}, ErrInvitationUnavailable
	}
	if !strings.Contains(domain, ".") || strings.HasPrefix(domain, "[") {
		return nil, guestTarget{}, invalid
	}
	return nil, guestTarget{Address: email}, nil
}

// Enqueue one private envelope per guest in the same commit as the room.
// The existing delivery worker handles local inboxes and retryable outbound mail.
func (g guestBatch) enqueue(ctx context.Context, tx *sql.Tx, v Meeting) error {
	if len(g.targets) == 0 {
		return nil
	}
	title := "Приглашение на видеовстречу «" + v.Title + "»"
	text := g.sender.Email + " приглашает вас на встречу «" + v.Title + "».\r\n\r\n" + g.link +
		"\r\n\r\nОткройте ссылку, введите имя и дождитесь допуска организатором. Вход без учётной записи. Ссылка действует до " +
		v.CreatedAt.Add(GuestLifetime).UTC().Format("02.01.2006 15:04 UTC") + ".\r\n"
	for _, to := range g.targets {
		id := storage.NewID()
		raw := mailcompose.BuildMessage(g.sender.Email, g.sender.DisplayName, []string{to.Address}, nil, nil, title, text, "", "<"+id+"@tayga>")
		if _, err := tx.ExecContext(ctx, `INSERT INTO calendar_deliveries(id,sender,recipient,recipient_user_id,subject,data,next_attempt,created_at,origin_json)
  VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, id, g.sender.Email, to.Address, to.UserID, title, raw, v.CreatedAt.UnixMilli(), v.CreatedAt.UnixNano(), InvitationOrigin); err != nil {
			return err
		}
	}
	return nil
}
