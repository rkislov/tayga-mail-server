// SPDX-License-Identifier: Apache-2.0
package vks

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/tayga/tms/internal/storage"
	"golang.org/x/crypto/bcrypt"
)

var (
	ErrGuestPINChanged = errors.New("guest link changed")
	ErrGuestPINInvalid = errors.New("invalid guest PIN")
	ErrGuestPINLimited = errors.New("guest PIN temporarily blocked")
)

const guestPINAttempts = 5
const guestPINCooldown = 5 * time.Minute

// Stored only in the private room record. The link fragment, PIN and usable
// guest credential are never stored. Email invitations have their own digest.
type guestPIN struct {
	LinkHash    string     `json:"link_hash"`
	Verifier    string     `json:"verifier"`
	InviteHash  string     `json:"invite_hash"`
	ExpiresAt   time.Time  `json:"expires_at"`
	Direct      bool       `json:"direct,omitempty"`
	Failures    int        `json:"failures,omitempty"`
	LockedUntil *time.Time `json:"locked_until,omitempty"`
}

func (p *guestPIN) active(now time.Time) bool {
	return p.valid() && now.Before(p.ExpiresAt)
}

func (p *guestPIN) valid() bool {
	return p != nil && !p.ExpiresAt.IsZero() && p.InviteHash != "" && p.LinkHash != "" && p.Verifier != ""
}

// Only instant meetings on the native service have owner-managed PINs.
// Calendar events and channel rooms have separate membership lifecycles.
func (m Meeting) SupportsGuestPIN() bool {
	return m.Backend() == ProviderSFU && m.ChannelID == "" && !m.IsCalendar() && !m.CreatedAt.IsZero() &&
		m.TenantID != "" && m.DomainID != "" && m.OwnerID != ""
}

func GuestLinkInfo(raw string, now time.Time) (pinExpiry string, direct bool, emailExpiry string) {
	var record guestRoomRecord
	if json.Unmarshal([]byte(raw), &record) != nil {
		return
	}
	if until := record.emailExpiry(); now.Before(until) {
		emailExpiry = until.UTC().Format(time.RFC3339Nano)
	}
	if record.PIN.active(now) {
		pinExpiry = record.PIN.ExpiresAt.UTC().Format(time.RFC3339Nano)
		direct = record.PIN.Direct
	}
	return
}

func (m Meetings) instantRoom(ctx context.Context, room string) (guestRoomRecord, string, error) {
	raw, ok, err := m.Store.GetSetting(ctx, "vks.meeting:"+room)
	if err != nil {
		return guestRoomRecord{}, "", err
	}
	var r guestRoomRecord
	if !ok || json.Unmarshal([]byte(raw), &r) != nil || r.Room != room || !r.SupportsGuestPIN() {
		return guestRoomRecord{}, "", storage.ErrNotFound
	}
	return r, raw, nil
}

func (m Meetings) storePIN(ctx context.Context, room, raw string, pin *guestPIN) (bool, error) {
	// Preserve other fields even during a rolling upgrade. Serialize attempts,
	// replacement and revocation against the exact record that was verified.
	return m.updateGuestRecord(ctx, room, raw, func(fields map[string]json.RawMessage) error {
		if pin == nil {
			delete(fields, "guest_pin")
		} else {
			b, err := json.Marshal(pin)
			if err != nil {
				return err
			}
			fields["guest_pin"] = b
		}
		return nil
	})
}

func (m Meetings) updateGuestRecord(ctx context.Context, room, raw string, change func(map[string]json.RawMessage) error) (bool, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		return false, err
	}
	if err := change(fields); err != nil {
		return false, err
	}
	next, err := json.Marshal(fields)
	if err != nil {
		return false, err
	}
	return m.Store.CompareAndSwapSetting(ctx, "vks.meeting:"+room, raw, string(next))
}

func pinLinkHash(room, link string) string {
	sum := sha256.Sum256([]byte("guest-link:" + room + ":" + link))
	return hex.EncodeToString(sum[:])
}

// Produce the existing guest protocol's bearer after verification. Both
// the high-entropy URL secret and the server-side salted verifier are needed.
// Neither the link alone nor a client-computed PIN guess is a guest bearer.
func (p *guestPIN) invite(room, link string) string {
	mac := hmac.New(sha256.New, []byte(p.Verifier))
	mac.Write([]byte("guest-admission:" + room + ":" + link))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

type IssuedGuestPIN struct {
	Link, PIN   string
	ExpiresAt   time.Time
	RevokedHash string
}

type GuestLinkChange struct {
	Expected              string
	Direct, Revoke, Email bool
}

func (m Meetings) ChangeGuestLink(ctx context.Context, user *storage.User, room string, change GuestLinkChange) (IssuedGuestPIN, error) {
	var out IssuedGuestPIN
	record, raw, err := m.instantRoom(ctx, room)
	if err != nil {
		return out, err
	}
	if user == nil || user.ID != record.OwnerID || user.AuthSource == "resource" || !record.Allows(user) || m.Policy.Provider != ProviderSFU || !m.Policy.Enabled {
		return out, storage.ErrNotFound
	}
	now := time.Now().UTC()
	if change.Email {
		expires := record.emailExpiry()
		if !change.Revoke || !now.Before(expires) || change.Expected != expires.UTC().Format(time.RFC3339Nano) {
			return out, ErrGuestPINChanged
		}
		ok, err := m.updateGuestRecord(ctx, room, raw, func(fields map[string]json.RawMessage) error {
			delete(fields, "guest_token_hash")
			delete(fields, "guest_expires_at")
			return nil
		})
		if err != nil {
			return out, err
		}
		if !ok {
			return out, ErrGuestPINChanged
		}
		out.RevokedHash = record.GuestHash
		return out, nil
	}
	current := "none"
	if record.PIN.active(now) {
		current = record.PIN.ExpiresAt.UTC().Format(time.RFC3339Nano)
	}
	if change.Expected != "" && change.Expected != current {
		return out, ErrGuestPINChanged
	}
	if record.PIN != nil {
		out.RevokedHash = record.PIN.InviteHash
	}
	var p *guestPIN
	if !change.Revoke {
		var key [32]byte
		rand.Read(key[:])
		out.Link = base64.RawURLEncoding.EncodeToString(key[:])
		n, err := rand.Int(rand.Reader, big.NewInt(1000000))
		if err != nil {
			return IssuedGuestPIN{}, err
		}
		out.PIN = fmt.Sprintf("%06d", n.Int64())
		out.ExpiresAt = now.Add(GuestLifetime)
		v, err := bcrypt.GenerateFromPassword([]byte(out.Link+":"+out.PIN), bcrypt.DefaultCost)
		if err != nil {
			return IssuedGuestPIN{}, err
		}
		p = &guestPIN{Direct: change.Direct, LinkHash: pinLinkHash(room, out.Link), Verifier: string(v), ExpiresAt: out.ExpiresAt}
		sum := sha256.Sum256([]byte("invite:" + p.invite(room, out.Link)))
		p.InviteHash = hex.EncodeToString(sum[:])
	}
	ok, err := m.storePIN(ctx, room, raw, p)
	if err != nil {
		return IssuedGuestPIN{}, err
	}
	if !ok {
		return IssuedGuestPIN{}, ErrGuestPINChanged
	}
	return out, nil
}

// VerifyGuestPIN charges failures to the link on all coordinators. Only
// a valid 256-bit link can spend the PIN budget or initiate bcrypt work.
func (m Meetings) VerifyGuestPIN(ctx context.Context, room, link, pin string) (string, error) {
	var checked string
	var valid bool
	for range guestPINAttempts + 1 {
		record, raw, err := m.instantRoom(ctx, room)
		if err != nil {
			return "", err
		}
		p := record.PIN
		now := time.Now().UTC()
		if !p.active(now) || subtle.ConstantTimeCompare([]byte(pinLinkHash(room, link)), []byte(p.LinkHash)) != 1 {
			return "", storage.ErrNotFound
		}
		if p.LockedUntil != nil {
			if now.Before(*p.LockedUntil) {
				return "", ErrGuestPINLimited
			}
			p.LockedUntil = nil
			p.Failures = 0
		}
		if checked != p.Verifier {
			checked = p.Verifier
			valid = len(pin) == 6
			for _, c := range pin {
				if c < '0' || c > '9' {
					valid = false
					break
				}
			}
			valid = valid && bcrypt.CompareHashAndPassword([]byte(p.Verifier), []byte(link+":"+pin)) == nil
		}
		if !p.active(time.Now()) {
			return "", storage.ErrNotFound
		}
		if valid {
			p.Failures = 0
		} else {
			p.Failures++
			if p.Failures >= guestPINAttempts {
				until := time.Now().UTC().Add(guestPINCooldown)
				p.LockedUntil = &until
			}
		}
		ok, err := m.storePIN(ctx, room, raw, p)
		if err != nil {
			return "", err
		}
		if !ok {
			continue
		}
		if !valid {
			return "", ErrGuestPINInvalid
		}
		return p.invite(room, link), nil
	}
	return "", ErrGuestPINLimited
}
