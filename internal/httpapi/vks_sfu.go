package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/vks"
)

func (s *Server) SetMeetings(service *meetings.Service) { s.meetings = service }

type sfuJoinResponse struct {
	CaptionChannel bool `json:"caption_channel,omitempty"`
	meetings.Join
	Watermark string `json:"watermark,omitempty"`
}

func (s *Server) handleSFUNodes(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if _, ok := s.requireGlobalAdmin(w, r); !ok {
		return
	}
	nodes := []meetings.NodeStatus{}
	if s.meetings != nil {
		nodes = s.meetings.NodeStatuses(r.Context())
	}
	writeJSON(w, http.StatusOK, map[string]any{"nodes": nodes})
}

func (s *Server) handleVKSSFU(w http.ResponseWriter, r *http.Request, user *storage.User, policy vks.Effective, roomPath string) {
	parts := strings.Split(roomPath, "/")
	meeting, err := (vks.Meetings{Store: s.store}).Get(r.Context(), parts[0])
	if err != nil || s.vksMeetingProvider(r.Context(), meeting, user) != vks.ProviderSFU {
		writeMeetingError(w, meetings.ErrNotFound)
		return
	}
	s.serveSFURoom(w, r, user, policy, meeting, parts)
}

// serveSFURoom uses the exact meeting record authorized by the caller.
func (s *Server) serveSFURoom(w http.ResponseWriter, r *http.Request, user *storage.User, policy vks.Effective, meeting vks.Meeting, parts []string) {
	id, err := uuid.Parse(strings.TrimPrefix(meeting.Room, "tms-"))
	if err != nil {
		writeMeetingError(w, meetings.ErrNotFound)
		return
	}
	roomID := id.String()
	name := strings.TrimSpace(user.DisplayName)
	if name == "" {
		name = user.Email
	}
	account := meetings.Account{TenantID: user.TenantID, UserID: user.ID, Name: name, Email: user.Email}
	switch {
	case len(parts) == 1 && r.Method == http.MethodGet:
		room, err := s.sfuRoom(r.Context(), account, meeting, roomID)
		if err != nil {
			writeMeetingError(w, err)
			return
		}
		room.ID = meeting.Room
		writeJSON(w, http.StatusOK, room)
	case len(parts) == 2 && parts[1] == "join" && r.Method == http.MethodPost:
		s.joinSFURoom(w, r, account, meeting, roomID, policy)
	case len(parts) == 3 && parts[1] == "waiting" && len(parts[2]) == 36 && r.Method == http.MethodPost:
		if !meeting.CanModerateGuests(user.ID) {
			writeMeetingError(w, meetings.ErrNotFound)
			return
		}
		var input struct {
			Decision meetings.LobbyStatus `json:"decision"`
		}
		if err := decodeMeetingRequest(w, r, &input, 256); err != nil {
			writeMeetingError(w, meetings.ErrInvalid)
			return
		}
		if err := s.meetings.DecideGuestAdmission(account, roomID, parts[2], input.Decision); err != nil {
			writeMeetingError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case len(parts) >= 3 && parts[1] == "participants" && len(parts[2]) == 36:
		s.meetingParticipant(w, r, account, roomID, parts[2:], meeting.DomainID, policy)
	default:
		writeMeetingError(w, meetings.ErrNotFound)
	}
}

func (s *Server) joinSFURoom(w http.ResponseWriter, r *http.Request, account meetings.Account, meeting vks.Meeting, roomID string, policy vks.Effective) {
	credentials, err := s.vksICE(policy, meeting.TenantID, meeting.DomainID, account.UserID)
	if err != nil {
		writeMeetingError(w, meetings.ErrUnavailable)
		return
	}
	if _, err := s.sfuRoom(r.Context(), account, meeting, roomID); err != nil {
		writeMeetingError(w, err)
		return
	}
	joined, err := s.meetings.Join(account, roomID)
	if err != nil {
		writeMeetingError(w, err)
		return
	}
	if len(credentials.ICEServers) > 0 {
		joined.ICEServers = make([]meetings.ICEServer, 0, len(credentials.ICEServers))
		for _, ice := range credentials.ICEServers {
			joined.ICEServers = append(joined.ICEServers, meetings.ICEServer(ice))
		}
	}
	joined.Room.ID = meeting.Room
	// The owner can enable PIN access in another tab after joining. Let
	// the client display new requests, but still authorize each decision
	// against the current room record in serveSFURoom.
	joined.CanModerateGuests = meeting.CanModerateGuests(account.UserID) ||
		(meeting.SupportsGuestPIN() && account.UserID == meeting.OwnerID)
	response := sfuJoinResponse{Join: joined, CaptionChannel: true}
	brand, err := s.resolveBranding(r.Context(), meeting.TenantID, meeting.DomainID)
	if err != nil {
		s.log.Warn("cannot load SFU meeting branding", "error", err)
	} else if brand.MeetingWatermark {
		response.Watermark = brand.Image
	}
	writeJSON(w, http.StatusCreated, response)
}

func (s *Server) sfuRoom(ctx context.Context, account meetings.Account, meeting vks.Meeting, roomID string) (meetings.Room, error) {
	if room, err := s.meetings.Room(account, roomID); err == nil {
		return room, nil
	}
	owner := meetings.Account{TenantID: meeting.TenantID, UserID: meeting.OwnerID}
	input := meetings.CreateOptions{Title: meeting.Title, Webinar: meeting.Webinar}
	if meeting.Webinar {
		for _, userID := range meeting.Participants {
			user, err := s.store.GetUserByID(ctx, userID)
			if errors.Is(err, storage.ErrNotFound) {
				continue
			}
			if err != nil {
				return meetings.Room{}, err
			}
			if user.Enabled && user.TenantID == meeting.TenantID && user.DomainID == meeting.DomainID {
				input.Speakers = append(input.Speakers, user.Email)
			}
		}
	}
	return s.meetings.EnsureRoom(owner, roomID, input)
}

func (s *Server) vksICE(policy vks.Effective, tenantID, domainID, userID string) (vks.ICECredentials, error) {
	cfg := s.cfgLive().VKS
	secret := ""
	if len(policy.TURNURLs) != 0 {
		raw, err := os.ReadFile(cfg.TURNSecretFile)
		if err != nil {
			return vks.ICECredentials{}, err
		}
		secret = strings.TrimSpace(string(raw))
	}
	ice := vks.ICEConfig{STUNURLs: policy.STUNURLs, TURNURLs: policy.TURNURLs, Secret: secret, TTL: cfg.TURNTTL}
	return ice.Credentials(time.Now(), tenantID, domainID, userID)
}

func (s *Server) meetingParticipant(w http.ResponseWriter, r *http.Request, account meetings.Account, room string, path []string, domainID string, policy vks.Effective) {
	service := s.meetings
	session := path[0]
	switch {
	case len(path) == 2 && path[1] == "dial" && r.Method == "POST":
		s.gatewayDial(w, r, account, room, session)
	case len(path) == 1 && r.Method == http.MethodDelete:
		if err := service.Leave(account, room, session); err != nil {
			writeMeetingError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case len(path) == 2 && path[1] == "offer" && r.Method == http.MethodPost:
		var offer struct {
			VideoWindows int    `json:"video_windows,omitempty"`
			SDP          string `json:"sdp"`
		}
		if err := decodeMeetingRequest(w, r, &offer, 2*meetings.MaxOfferSize); err != nil {
			writeMeetingError(w, meetings.ErrInvalid)
			return
		}
		answer, err := service.NegotiateWindows(r.Context(), account, room, session, offer.SDP, offer.VideoWindows)
		if err != nil {
			if !errors.Is(err, meetings.ErrInvalid) && !errors.Is(err, meetings.ErrNotFound) &&
				!errors.Is(err, meetings.ErrConflict) && !errors.Is(err, context.Canceled) {
				s.log.Warn("cannot negotiate meeting media", "error", err)
			}
			writeMeetingError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"sdp": answer})
	case len(path) == 2 && path[1] == "state" && r.Method == http.MethodPost:
		var input meetings.StateRequest
		if err := decodeMeetingRequest(w, r, &input, 1024); err != nil {
			writeMeetingError(w, meetings.ErrInvalid)
			return
		}
		state, err := service.Sync(r.Context(), account, room, session, input)
		if err != nil {
			writeMeetingError(w, err)
			return
		}
		if state.Reconnect {
			// A user's effective TURN policy may differ from the default
			// meeting service. Reissue time-limited credentials as on join.
			ice, e := s.vksICE(policy, account.TenantID, domainID, account.UserID)
			if e != nil {
				writeMeetingError(w, meetings.ErrUnavailable)
				return
			}
			if len(ice.ICEServers) > 0 {
				state.ICEServers = nil
				for _, server := range ice.ICEServers {
					state.ICEServers = append(state.ICEServers, meetings.ICEServer(server))
				}
			}
		}
		writeJSON(w, http.StatusOK, state)
	default:
		writeMeetingError(w, meetings.ErrNotFound)
	}
}

func decodeMeetingRequest(w http.ResponseWriter, r *http.Request, dest any, limit int64) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dest); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return meetings.ErrInvalid
	}
	return nil
}

func writeMeetingError(w http.ResponseWriter, err error) {
	status, message := http.StatusInternalServerError, "meeting_error"
	switch {
	case errors.Is(err, meetings.ErrGuestAdmission):
		status, message = http.StatusForbidden, "meeting_guest_admission_required"
	case errors.Is(err, meetings.ErrLobbyDecided):
		status, message = http.StatusConflict, "meeting_guest_decided"
	case errors.Is(err, meetings.ErrLobbyExpired):
		status, message = http.StatusNotFound, "meeting_guest_request_expired"
	case errors.Is(err, meetings.ErrInvalid):
		status, message = http.StatusBadRequest, "meeting_invalid"
	case errors.Is(err, meetings.ErrNotFound):
		status, message = http.StatusNotFound, "meeting_not_found"
	case errors.Is(err, meetings.ErrFull):
		status, message = http.StatusConflict, "meeting_full"
	case errors.Is(err, meetings.ErrConflict):
		status, message = http.StatusConflict, "meeting_conflict"
	case errors.Is(err, meetings.ErrLimit):
		status, message = http.StatusTooManyRequests, "meeting_limit"
	case errors.Is(err, meetings.ErrUnavailable):
		status, message = http.StatusServiceUnavailable, "meeting_connect_failed"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		status, message = http.StatusGatewayTimeout, "meeting_connect_failed"
	}
	writeJSON(w, status, map[string]string{"error": message})
}
