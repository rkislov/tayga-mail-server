// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/vks"
)

const pinExchangePrefix = "/api/v1/vks/guest-pin/"

// Keep credentials out of query strings and of routing/placement keys.
// Only the two exact catalog actions can reach the standalone handlers.
func pinCatalogRoom(r *http.Request) (room string, exchange bool) {
	if r.URL.EscapedPath() != r.URL.Path {
		return "", false
	}
	if id, ok := strings.CutPrefix(r.URL.Path, pinExchangePrefix); ok && r.Method == http.MethodPost {
		if _, ok := calendarMeetingID(id); ok {
			return id, true
		}
	}
	path, ok := strings.CutPrefix(r.URL.Path, "/api/v1/vks/meetings/")
	if ok && (r.Method == http.MethodPost || r.Method == http.MethodDelete) {
		if id, ok := strings.CutSuffix(path, "/guest-link"); ok {
			if _, ok := calendarMeetingID(id); ok {
				return id, false
			}
		}
	}
	return "", false
}

type vksRoomCard struct {
	vks.Meeting
	EmailExpiresAt string `json:"guest_email_expires_at,omitempty"`
	Live           bool   `json:"live,omitempty"`
	PINDirect      bool   `json:"guest_pin_direct,omitempty"`
	PINAvailable   bool   `json:"guest_pin_available,omitempty"`
	PINExpiresAt   string `json:"guest_pin_expires_at,omitempty"`
}

func (s *Server) changeGuestPIN(w http.ResponseWriter, r *http.Request, user *storage.User, catalog vks.Meetings, room string) {
	revoke := r.Method == http.MethodDelete
	// Older clients explicitly promise a waiting room and send {}.
	var input struct {
		Admission string `json:"admission"`
	}
	if !revoke && r.ContentLength != 0 && (decodeMeetingRequest(w, r, &input, 256) != nil ||
		(input.Admission != "" && input.Admission != "direct" && input.Admission != "approval")) {
		writeJSON(w, 400, map[string]string{"error": "invalid request"})
		return
	}
	base := s.calendarVideoMeetingBase(r.Context(), user)
	if base == nil {
		writeJSON(w, 404, map[string]string{"error": "meeting_guest_pin_unavailable"})
		return
	}
	kind := r.Header.Get("X-Tayga-Guest-Type")
	if kind != "" && (kind != "email" || !revoke) {
		writeJSON(w, 400, map[string]string{"error": "invalid request"})
		return
	}
	issued, err := catalog.ChangeGuestLink(r.Context(), user, room, vks.GuestLinkChange{
		Expected: r.Header.Get("X-Tayga-Guest-Expires"), Revoke: revoke, Email: kind == "email", Direct: input.Admission == "direct",
	})
	switch {
	case errors.Is(err, storage.ErrNotFound):
		writeJSON(w, 404, map[string]string{"error": "meeting_guest_pin_unavailable"})
		return
	case errors.Is(err, vks.ErrGuestPINChanged):
		writeJSON(w, 409, map[string]string{"error": "meeting_guest_pin_changed"})
		return
	case err != nil:
		writeJSON(w, 503, map[string]string{"error": "meeting_guest_pin_unavailable"})
		return
	}
	// Coordinator restores also check every current hash. Disconnect active
	// sessions on this node immediately without affecting other invitations.
	if issued.RevokedHash != "" && s.meetings != nil {
		id, _ := calendarMeetingID(room)
		s.meetings.RevokeGuests(user.TenantID, id, issued.RevokedHash)
	}
	if revoke {
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	link := url.URL{Scheme: base.Scheme, Host: base.Host, Path: "/meeting", RawQuery: url.Values{"room": {room}}.Encode(), Fragment: "guest_pin=" + issued.Link}
	writeJSON(w, 200, map[string]any{"url": link.String(), "pin": issued.PIN, "expires_at": issued.ExpiresAt})
}

func (s *Server) exchangeGuestPIN(w http.ResponseWriter, r *http.Request, room string) {
	missing := func() { writeJSON(w, 404, map[string]string{"error": "meeting_guest_pin_expired"}) }
	var body struct {
		Link string `json:"link"`
		PIN  string `json:"pin"`
	}
	if decodeMeetingRequest(w, r, &body, 512) != nil || !isCalendarGuestSecret(body.Link) {
		missing()
		return
	}
	invite, err := (vks.Meetings{Store: s.store}).VerifyGuestPIN(r.Context(), room, body.Link, body.PIN)
	switch {
	case errors.Is(err, storage.ErrNotFound):
		missing()
		return
	case errors.Is(err, vks.ErrGuestPINLimited):
		w.Header().Set("Retry-After", "300")
		writeJSON(w, 429, map[string]string{"error": "meeting_guest_pin_limit"})
		return
	case errors.Is(err, vks.ErrGuestPINInvalid):
		writeJSON(w, 403, map[string]string{"error": "meeting_guest_pin_invalid"})
		return
	case err != nil:
		writeJSON(w, 503, map[string]string{"error": "meeting_guest_pin_unavailable"})
		return
	}
	req, _, err := s.resolveGuestRoom(r.Context(), room, calendarGuestHash("invite", invite), false)
	if err != nil || req.meeting.IsCalendar() || !s.vksAvailable(req.policy) {
		missing()
		return
	}
	writeJSON(w, 200, map[string]string{"invite": invite})
}
