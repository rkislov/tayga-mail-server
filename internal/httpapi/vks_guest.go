package httpapi

import (
	"crypto/subtle"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tayga/tms/internal/calutil"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/vks"
)

const calendarGuestPath = "/api/v1/vks/guest/"

func (s *Server) handleCalendarVideoGuest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	roomPath := strings.TrimPrefix(r.URL.Path, calendarGuestPath)
	parts := strings.Split(roomPath, "/")
	roomID, validRoom := calendarMeetingID(parts[0])
	invite := r.Header.Get("X-Tayga-Guest-Invite")
	if !validRoom || !isCalendarGuestSecret(invite) || s.meetings == nil {
		writeMeetingError(w, meetings.ErrNotFound)
		return
	}
	inviteHash := calendarGuestHash("invite", invite)
	record, err := s.store.GetCalendarVideoMeeting(r.Context(), parts[0])
	if err != nil || subtle.ConstantTimeCompare([]byte(record.GuestTokenHash), []byte(inviteHash)) != 1 {
		writeMeetingError(w, meetings.ErrNotFound)
		return
	}
	event, err := s.store.GetCalendarObjectByID(r.Context(), record.EventID)
	if err != nil {
		writeMeetingError(w, meetings.ErrNotFound)
		return
	}
	service := vks.Meetings{Store: s.store}
	meeting, err := service.CalendarMeetingFromEvent(r.Context(), record, event)
	if err != nil {
		writeMeetingError(w, meetings.ErrNotFound)
		return
	}
	policy, err := s.vksPolicies().Resolve(r.Context(), vks.Scope{TenantID: meeting.TenantID, DomainID: meeting.DomainID})
	if err != nil || policy.Provider != vks.ProviderSFU || !s.vksAvailable(policy) {
		writeMeetingError(w, meetings.ErrNotFound)
		return
	}
	if len(parts) == 1 && r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, map[string]string{"id": meeting.Room, "title": meeting.Title})
		return
	}
	sessionSecret := r.Header.Get("X-Tayga-Guest-Session")
	if !isCalendarGuestSecret(sessionSecret) {
		writeMeetingError(w, meetings.ErrNotFound)
		return
	}
	account := meetings.Account{TenantID: meeting.TenantID, GuestInvite: inviteHash,
		UserID: "guest:" + calendarGuestHash("session:"+inviteHash, sessionSecret)}
	waiting := len(parts) == 2 && parts[1] == "waiting"
	if waiting && r.Method == http.MethodDelete {
		s.meetings.WithdrawGuestAdmission(account, roomID)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	participant := len(parts) >= 3 && parts[1] == "participants" && len(parts[2]) == 36
	if participant && len(parts) == 3 && r.Method == http.MethodDelete {
		s.meetingParticipant(w, r, s.meetings, account, roomID, parts[2:])
		return
	}
	if !calendarGuestScheduled(event.Data, time.Now()) {
		if waiting {
			s.meetings.WithdrawGuestAdmission(account, roomID)
		}
		if participant {
			_ = s.meetings.Leave(account, roomID, parts[2])
		}
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "meeting_guest_schedule"})
		return
	}
	switch {
	case waiting && r.Method == http.MethodPost:
		var input struct {
			Name string `json:"name"`
		}
		if err := decodeMeetingRequest(w, r, &input, 512); err != nil {
			writeMeetingError(w, meetings.ErrInvalid)
			return
		}
		account.Name = strings.TrimSpace(input.Name)
		if account.Name == "" || utf8.RuneCountInString(account.Name) > 60 || strings.ContainsFunc(account.Name, func(r rune) bool {
			return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)
		}) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "meeting_guest_name_invalid"})
			return
		}
		if _, err := s.sfuRoom(r.Context(), account, meeting, roomID); err != nil {
			writeMeetingError(w, err)
			return
		}
		status, err := s.meetings.RequestGuestAdmission(account, roomID)
		writeGuestAdmission(w, status, err)
	case waiting && r.Method == http.MethodGet:
		status, err := s.meetings.GuestAdmission(account, roomID)
		writeGuestAdmission(w, status, err)
	case len(parts) == 2 && parts[1] == "join" && r.Method == http.MethodPost:
		s.joinSFURoom(w, r, account, meeting, roomID, policy)
	case participant:
		s.meetingParticipant(w, r, s.meetings, account, roomID, parts[2:])
	default:
		writeMeetingError(w, meetings.ErrNotFound)
	}
}

func writeGuestAdmission(w http.ResponseWriter, status meetings.LobbyStatus, err error) {
	if err != nil {
		writeMeetingError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]meetings.LobbyStatus{"status": status})
}

// Use the current calendar interval, including rescheduled or cancelled occurrences.
func calendarGuestScheduled(data string, now time.Time) bool {
	from, to := now.Add(-time.Hour), now.Add(15*time.Minute)
	items, err := calutil.ExpandOccurrences(data, from, to.Add(time.Nanosecond))
	if err != nil {
		return false
	}
	for _, event := range items {
		if !event.Start.After(to) && event.End.After(from) {
			return true
		}
	}
	return false
}
