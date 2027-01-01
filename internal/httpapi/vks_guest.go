package httpapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tayga/tms/internal/calutil"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/vks"
)

const calendarGuestPath = "/api/v1/vks/guest/"

// A preview needs a valid invitation but does not open a room. Both the
// normal handler and the cluster resolver use the same authorization checks.
type calendarGuestRequest struct {
	roomID    string
	parts     []string
	account   meetings.Account
	meeting   vks.Meeting
	policy    vks.Effective
	scheduled bool
	direct    bool
}

// calendarGuestRoom is also used to invalidate restored sessions. Preserve
// storage errors so a failed read isn't interpreted as a revoked invitation.
func (s *Server) calendarGuestRoom(ctx context.Context, record storage.CalendarVideoMeeting) (*calendarGuestRequest, error) {
	if record.GuestTokenHash == "" {
		return nil, storage.ErrNotFound
	}
	event, err := s.store.GetCalendarObjectByID(ctx, record.EventID)
	if err != nil {
		return nil, err
	}
	meet := vks.Meetings{Store: s.store}
	meeting, err := meet.CalendarMeetingFromEvent(ctx, record, event)
	if err != nil {
		return nil, err
	}
	if meeting.TenantID == "" || meeting.DomainID == "" || meeting.OwnerID == "" || !meeting.IsCalendar() {
		return nil, storage.ErrNotFound
	}
	policy, err := s.vksPolicies().Resolve(ctx, vks.Scope{TenantID: meeting.TenantID, DomainID: meeting.DomainID})
	if err != nil {
		return nil, err
	}
	if !policy.Enabled || policy.Provider != vks.ProviderSFU {
		return nil, storage.ErrNotFound
	}
	return &calendarGuestRequest{meeting: meeting, policy: policy, scheduled: calendarGuestScheduled(event.Data, time.Now())}, nil
}

// Scheduled and instant conferences share the guest admission protocol. A
// revoked calendar invitation must never fall back to another room. Only
// the internal cluster lookup omits expectedHash to read the current verifiers.
func (s *Server) resolveGuestRoom(ctx context.Context, room, expectedHash string, continuing bool) (*calendarGuestRequest, []string, error) {
	record, err := s.store.GetCalendarVideoMeeting(ctx, room)
	if err == nil {
		if record.Room != room || (expectedHash != "" && subtle.ConstantTimeCompare([]byte(record.GuestTokenHash), []byte(expectedHash)) != 1) {
			return nil, nil, storage.ErrNotFound
		}
		req, err := s.calendarGuestRoom(ctx, record)
		return req, []string{record.GuestTokenHash}, err
	}
	if !errors.Is(err, storage.ErrNotFound) {
		return nil, nil, err
	}
	meeting, grants, err := (vks.Meetings{Store: s.store}).GuestRoom(ctx, room, continuing)
	if err != nil {
		return nil, nil, err
	}
	var hashes []string
	matched, direct := false, false
	for _, grant := range grants {
		hashes = append(hashes, grant.Hash)
		if subtle.ConstantTimeCompare([]byte(grant.Hash), []byte(expectedHash)) == 1 {
			matched, direct = true, grant.Direct
		}
	}
	if expectedHash != "" && !matched {
		return nil, nil, storage.ErrNotFound
	}
	owner, err := s.store.GetUserByID(ctx, meeting.OwnerID)
	if err != nil {
		return nil, nil, err
	}
	if !owner.Enabled || owner.AuthSource == "resource" || owner.TenantID != meeting.TenantID || owner.DomainID != meeting.DomainID {
		return nil, nil, storage.ErrNotFound
	}
	policy, err := s.vksPolicies().Resolve(ctx, vks.Scope{TenantID: meeting.TenantID, DomainID: meeting.DomainID})
	if err != nil {
		return nil, nil, err
	}
	if !policy.Enabled || policy.Provider != vks.ProviderSFU {
		return nil, nil, storage.ErrNotFound
	}
	return &calendarGuestRequest{meeting: meeting, policy: policy, scheduled: true, direct: direct}, hashes, nil
}

func validCalendarGuestAction(method string, parts []string) bool {
	switch len(parts) {
	case 1:
		return method == http.MethodGet
	case 2:
		switch parts[1] {
		case "join":
			return method == http.MethodPost
		case "waiting":
			return method == http.MethodPost || method == http.MethodGet || method == http.MethodDelete
		}
	case 3, 4:
		return parts[1] == "participants" && validClusterSFUAction(method, parts)
	}
	return false
}

func (s *Server) calendarGuestRequest(r *http.Request) (*calendarGuestRequest, error) {
	path, ok := strings.CutPrefix(r.URL.Path, calendarGuestPath)
	parts := strings.SplitN(path, "/", 5)
	roomID, validRoom := calendarMeetingID(parts[0])
	if !ok || !validRoom || r.URL.EscapedPath() != r.URL.Path || !validCalendarGuestAction(r.Method, parts) {
		return nil, meetings.ErrNotFound
	}
	invite := r.Header.Values("X-Tayga-Guest-Invite")
	if len(invite) != 1 || !isCalendarGuestSecret(invite[0]) {
		return nil, meetings.ErrNotFound
	}
	inviteHash := calendarGuestHash("invite", invite[0])
	session := r.Header.Values("X-Tayga-Guest-Session")
	if len(parts) > 1 && (len(session) != 1 || !isCalendarGuestSecret(session[0])) {
		return nil, meetings.ErrNotFound
	}
	// Only participant operations verify a live member lease and a session ID.
	continuing := len(parts) >= 3 && parts[1] == "participants"
	req, _, err := s.resolveGuestRoom(r.Context(), parts[0], inviteHash, continuing)
	if err != nil {
		return nil, meetings.ErrNotFound
	}
	req.roomID, req.parts = roomID, parts
	if len(parts) > 1 {
		req.account = meetings.Account{TenantID: req.meeting.TenantID, GuestInvite: inviteHash,
			UserID: "guest:" + calendarGuestHash("session:"+inviteHash, session[0])}
	}
	return req, nil
}

// ClusterGuestInvites returns every active invitation that may keep existing
// guests or admission requests alive. A calendar edit may have been committed
// on a different node, including while a coordinator was unavailable.
func (s *Server) ClusterGuestInvites(ctx context.Context, tenant, roomID string) ([]string, error) {
	room := "tms-" + strings.ReplaceAll(roomID, "-", "")
	if id, ok := calendarMeetingID(room); !ok || id != roomID || tenant == "" {
		return nil, nil
	}
	req, hashes, err := s.resolveGuestRoom(ctx, room, "", true)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if req.meeting.TenantID != tenant || req.meeting.Room != room || !req.scheduled {
		return nil, nil
	}
	return hashes, nil
}

func (s *Server) handleCalendarVideoGuest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	req, err := s.calendarGuestRequest(r)
	if err != nil || s.meetings == nil {
		writeMeetingError(w, meetings.ErrNotFound)
		return
	}
	s.serveCalendarVideoGuest(w, r, req)
}

func (s *Server) serveCalendarVideoGuest(w http.ResponseWriter, r *http.Request, req *calendarGuestRequest) {
	roomID, parts, meeting, account := req.roomID, req.parts, req.meeting, req.account
	if len(parts) == 1 && r.Method == http.MethodGet {
		preview := map[string]any{"id": meeting.Room, "title": meeting.Title}
		if req.direct {
			preview["direct_entry"] = true
		}
		writeJSON(w, http.StatusOK, preview)
		return
	}
	waiting := len(parts) == 2 && parts[1] == "waiting"
	if waiting && r.Method == http.MethodDelete {
		s.meetings.WithdrawGuestAdmission(account, roomID)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	participant := len(parts) >= 3 && parts[1] == "participants" && len(parts[2]) == 36
	if participant && len(parts) == 3 && r.Method == http.MethodDelete {
		s.meetingParticipant(w, r, account, roomID, parts[2:], meeting.DomainID, req.policy)
		return
	}
	if !req.scheduled {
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
		status, err := s.meetings.RequestGuestAdmission(account, roomID, req.direct)
		writeGuestAdmission(w, status, err)
	case waiting && r.Method == http.MethodGet:
		status, err := s.meetings.GuestAdmission(account, roomID)
		writeGuestAdmission(w, status, err)
	case len(parts) == 2 && parts[1] == "join" && r.Method == http.MethodPost:
		s.joinSFURoom(w, r, account, meeting, roomID, req.policy)
	case participant:
		s.meetingParticipant(w, r, account, roomID, parts[2:], meeting.DomainID, req.policy)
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
