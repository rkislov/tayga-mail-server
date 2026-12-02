package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/vks"
)

func (s *Server) calendarVideoMeetingBase(ctx context.Context, organizer *storage.User) *url.URL {
	if s.meetings == nil || !organizer.Enabled || organizer.AuthSource == "resource" {
		return nil
	}
	policy, err := s.vksPolicies().Resolve(ctx, vks.Scope{TenantID: organizer.TenantID, DomainID: organizer.DomainID})
	if err != nil || policy.Provider != vks.ProviderSFU || !s.vksAvailable(policy) {
		return nil
	}
	link, err := url.Parse(s.cfgLive().HTTP.PublicURL)
	if err != nil || link.Scheme != "https" || link.Hostname() == "" || link.User != nil {
		return nil
	}
	return link
}

func calendarVideoMeetingLink(base *url.URL, room, guestToken string) string {
	link := url.URL{Scheme: base.Scheme, Host: base.Host, Path: "/"}
	query := url.Values{"room": {room}}
	if guestToken == "" {
		query.Set("app", "vks")
	} else {
		link.Path = "/meeting"
		link.Fragment = "guest=" + guestToken
	}
	link.RawQuery = query.Encode()
	return link.String()
}

func calendarMeetingID(room string) (string, bool) {
	raw, ok := strings.CutPrefix(room, "tms-")
	if !ok || len(raw) != 32 || raw != strings.ToLower(raw) {
		return "", false
	}
	id, err := uuid.Parse(raw)
	return id.String(), err == nil
}

func (s *Server) calendarGuestSettings(ctx context.Context, eventID, rawURL, organizerID string) (storage.CalendarVideoMeeting, bool) {
	link, err := url.Parse(rawURL)
	if err != nil || link.Scheme != "https" || link.Host == "" ||
		(link.Path != "/meeting" && (link.Path != "/" || link.Query().Get("app") != "vks")) {
		return storage.CalendarVideoMeeting{}, false
	}
	room := link.Query().Get("room")
	if _, ok := calendarMeetingID(room); !ok {
		return storage.CalendarVideoMeeting{}, false
	}
	record, err := s.store.GetCalendarVideoMeeting(ctx, room)
	return record, err == nil && record.EventID == eventID && record.OrganizerID == organizerID
}

func setCalendarGuestLink(base *url.URL, record *storage.CalendarVideoMeeting, enabled bool) string {
	var token string
	record.GuestTokenHash = ""
	if enabled {
		var secret [32]byte
		_, _ = rand.Read(secret[:])
		token = base64.RawURLEncoding.EncodeToString(secret[:])
		record.GuestTokenHash = calendarGuestHash("invite", token)
	}
	return calendarVideoMeetingLink(base, record.Room, token)
}

func calendarGuestHash(purpose, token string) string {
	sum := sha256.Sum256([]byte(purpose + ":" + token))
	return hex.EncodeToString(sum[:])
}

func isCalendarGuestSecret(token string) bool {
	if len(token) != 43 {
		return false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	return err == nil && len(raw) == 32
}
