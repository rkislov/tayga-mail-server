package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/vks"
)

const clusterSFUPrefix = "/api/v1/vks/sfu/"
const clusterJoinPrefix = "/api/v1/vks/join/"

var ErrCalendarGuestSchedule = errors.New("guest meeting outside calendar interval")

// IsClusterGuestPreview matches only the read-only landing-page lookup.
// The invitation check is performed by ClusterGuestPreview. No placement,
// capacity reservation or media service is needed to view the invitation.
func IsClusterGuestPreview(r *http.Request) bool {
	room, ok := strings.CutPrefix(r.URL.Path, calendarGuestPath)
	return ok && r.Method == http.MethodGet && !strings.Contains(room, "/")
}

func (s *Server) ClusterGuestPreview(w http.ResponseWriter, r *http.Request) bool {
	if !IsClusterGuestPreview(r) {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	guest, err := s.calendarGuestRequest(r)
	if err != nil {
		writeMeetingError(w, meetings.ErrNotFound)
		return true
	}
	s.serveCalendarVideoGuest(w, r, guest)
	return true
}

// ClusterMeeting is a read-only routing decision. A frontend has no local
// meetings service. Only a verified, authorized meeting can produce a key.
func (s *Server) ClusterMeeting(r *http.Request) (vks.Meeting, bool, error) {
	req, err := s.clusterMeetingRequest(r)
	if req == nil {
		return vks.Meeting{}, false, err
	}
	return req.meeting, true, nil
}

type clusterMeetingRequest struct {
	preflight bool
	parts     []string
	user      *storage.User
	guest     *calendarGuestRequest
	meeting   vks.Meeting
	policy    vks.Effective
}

func matchesClusterRoom(r *http.Request, tenant, roomID string) bool {
	route, ok := cluster.RequestRoute(r.Context())
	target := cluster.MeetingTarget{TenantID: tenant, RoomID: roomID}
	return !ok || route.Account == target.Key()
}

func (s *Server) clusterMeetingRequest(r *http.Request) (*clusterMeetingRequest, error) {
	if strings.HasPrefix(r.URL.Path, calendarGuestPath) {
		if IsClusterGuestPreview(r) {
			return nil, nil
		}
		guest, err := s.calendarGuestRequest(r)
		if err != nil || !matchesClusterRoom(r, guest.meeting.TenantID, guest.roomID) {
			return nil, meetings.ErrNotFound
		}
		// In particular, do not claim a coordinator for an early lobby request.
		if !guest.scheduled && r.Method != http.MethodDelete {
			return nil, ErrCalendarGuestSchedule
		}
		return &clusterMeetingRequest{guest: guest, meeting: guest.meeting}, nil
	}
	path, sfu := strings.CutPrefix(r.URL.Path, clusterSFUPrefix)
	if !sfu {
		var ok bool
		path, ok = strings.CutPrefix(r.URL.Path, clusterJoinPrefix)
		if !ok || r.Method != http.MethodPost {
			return nil, nil
		}
	}
	if !sfu && strings.Contains(path, "/") {
		return nil, nil
	}
	parts := strings.SplitN(path, "/", 5)
	roomID, valid := calendarMeetingID(parts[0])
	if !valid || r.URL.EscapedPath() != r.URL.Path || sfu && !validClusterSFUAction(r.Method, parts) {
		return nil, meetings.ErrNotFound
	}
	token := auth.ParseBearerToken(r.Header.Get("Authorization"))
	if token == "" {
		return nil, auth.ErrInvalidToken
	}
	ctx := r.Context()
	u, err := s.authn.AuthenticateToken(ctx, "", token)
	if err != nil || u == nil || !u.Enabled || u.AuthSource == "resource" {
		return nil, auth.ErrInvalidToken
	}
	store := vks.Meetings{Store: s.store}
	m, err := store.Get(ctx, parts[0])
	if err != nil || m.Room != parts[0] {
		return nil, meetings.ErrNotFound
	}
	if !sfu && (m.Backend() == vks.ProviderKontur || m.Backend() == vks.ProviderGomon) {
		return nil, nil
	}
	if (len(parts) == 1 && r.Method == http.MethodDelete || len(parts) > 1 && parts[1] == "bans") && m.OwnerID != u.ID {
		return nil, meetings.ErrNotFound
	}
	if len(parts) > 1 && parts[1] == "waiting" && (!m.IsCalendar() || m.OwnerID != u.ID) {
		return nil, meetings.ErrNotFound
	}
	if !matchesClusterRoom(r, m.TenantID, roomID) {
		return nil, meetings.ErrNotFound
	}
	if m.TenantID == "" || m.DomainID == "" || m.OwnerID == "" || !store.CanJoin(ctx, m, u) {
		return nil, meetings.ErrNotFound
	}
	// As in vksMeetingProvider, existing Jitsi rooms can migrate to SFU.
	if m.Backend() != vks.ProviderSFU && m.Backend() != vks.ProviderJitsi {
		return nil, meetings.ErrNotFound
	}
	policies := s.vksPolicies()
	policy, err := policies.Resolve(ctx, vks.Scope{TenantID: u.TenantID, DomainID: u.DomainID})
	if !sfu && err == nil && policy.Provider != vks.ProviderSFU {
		return nil, nil
	}
	if err != nil || !policy.Enabled || policy.Provider != vks.ProviderSFU {
		return nil, meetings.ErrNotFound
	}
	// A chat channel can span domains of the same tenant.
	if m.DomainID != u.DomainID {
		roomPolicy, err := policies.Resolve(ctx, vks.Scope{TenantID: m.TenantID, DomainID: m.DomainID})
		if !sfu && err == nil && roomPolicy.Provider != vks.ProviderSFU {
			return nil, nil
		}
		if err != nil || !roomPolicy.Enabled || roomPolicy.Provider != vks.ProviderSFU {
			return nil, meetings.ErrNotFound
		}
	}
	return &clusterMeetingRequest{preflight: !sfu, parts: parts, user: u, meeting: m, policy: policy}, nil
}

func validClusterSFUAction(method string, parts []string) bool {
	switch len(parts) {
	case 1:
		return method == http.MethodGet || method == http.MethodDelete
	case 2:
		return method == http.MethodPost && parts[1] == "join"
	case 3, 4:
		id, err := uuid.Parse(parts[2])
		if err != nil || id.String() != parts[2] {
			return false
		}
		if parts[1] == "waiting" {
			return len(parts) == 3 && method == http.MethodPost
		}
		if parts[1] == "bans" {
			return len(parts) == 3 && (method == http.MethodPost || method == http.MethodDelete)
		}
		if parts[1] == "participants" {
			if len(parts) == 3 {
				return method == http.MethodDelete
			}
			return method == http.MethodPost && (parts[3] == "offer" || parts[3] == "state" || parts[3] == "dial")
		}
	}
	return false
}

// ClusterMeetingHandler runs behind the cluster's authenticated route guard.
// Recheck access here because membership, policies or the meeting itself can
// change between placement and execution. Do not mount the full workspace mux.
func (s *Server) ClusterMeetingHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		req, err := s.clusterMeetingRequest(r)
		if errors.Is(err, auth.ErrInvalidToken) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		if errors.Is(err, ErrCalendarGuestSchedule) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "meeting_guest_schedule"})
			return
		}
		if err != nil || req == nil {
			writeMeetingError(w, meetings.ErrNotFound)
			return
		}
		if s.meetings == nil {
			writeMeetingError(w, meetings.ErrUnavailable)
			return
		}
		if req.guest != nil {
			s.serveCalendarVideoGuest(w, r, req.guest)
			return
		}
		s.authn.TrackToken(req.user, auth.ParseBearerToken(r.Header.Get("Authorization")), r.RemoteAddr, r.UserAgent())
		if len(req.parts) == 3 && req.parts[1] == "bans" {
			id, _ := calendarMeetingID(req.meeting.Room)
			if err := s.meetings.Ban(meetings.Account{TenantID: req.user.TenantID, UserID: req.user.ID}, id, req.parts[2], r.Method == http.MethodPost); err != nil {
				writeMeetingError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if len(req.parts) == 1 && r.Method == http.MethodDelete {
			id, _ := calendarMeetingID(req.meeting.Room)
			if err := s.meetings.End(meetings.Account{TenantID: req.user.TenantID, UserID: req.user.ID}, id); err != nil {
				writeMeetingError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if req.preflight {
			writeJSON(w, http.StatusOK, map[string]any{"provider": vks.ProviderSFU, "room": req.meeting.Room})
			return
		}
		s.serveSFURoom(w, r, req.user, req.policy, req.meeting, req.parts)
	})
}
