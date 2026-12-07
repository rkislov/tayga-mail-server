package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/tayga/tms/internal/notify"
	"github.com/tayga/tms/internal/sipserver"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/vks"
)

func (s *Server) startSIPVideoMeeting(w http.ResponseWriter, r *http.Request, user *storage.User, state sipserver.WebState, id string) {
	var call *sipserver.WebCallState
	for _, candidate := range []*sipserver.WebCallState{state.Call, state.Waiting} {
		if candidate != nil && candidate.ID == id && candidate.State == "active" {
			call = candidate
			break
		}
	}
	if call == nil || call.VideoRoom == "" || call.VideoPeer == "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "video is unavailable for this SIP call"})
		return
	}
	ctx := r.Context()
	peer, err := s.store.GetUserByID(ctx, call.VideoPeer)
	if err != nil || peer.ID == user.ID || peer.TenantID != user.TenantID || peer.DomainID != user.DomainID ||
		s.calendarVideoMeetingBase(ctx, user) == nil || s.calendarVideoMeetingBase(ctx, peer) == nil {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "video is unavailable for these accounts"})
		return
	}
	// Both web phones can request the upgrade simultaneously. The two legs
	// use one room and only the account that creates it sends an invitation.
	meeting := vks.Meeting{Provider: vks.ProviderSFU, Room: call.VideoRoom, Title: "Видеозвонок",
		TenantID: user.TenantID, DomainID: user.DomainID, OwnerID: user.ID, Participants: []string{peer.ID},
		CreatedAt: time.Now().UTC()}
	data, err := json.Marshal(meeting)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot create video call"})
		return
	}
	created, err := s.store.PutSettingIfAbsent(ctx, "vks.meeting:"+meeting.Room, string(data))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "cannot create video call"})
		return
	}
	if created {
		name := strings.TrimSpace(user.DisplayName)
		if name == "" {
			name = user.Email
		}
		event := notify.Event{Kind: notify.KindSystem, Title: "Приглашение в видеозвонок", Body: name, Href: "vks?room=" + meeting.Room}
		if err := s.notify.Publish(peer.ID, event); err != nil {
			s.log.Warn("cannot deliver SIP video invitation", "room", meeting.Room, "error", err)
		}
	} else {
		existing, err := (vks.Meetings{Store: s.store}).Get(ctx, meeting.Room)
		if err != nil || !existing.Allows(user) || !existing.Allows(peer) || existing.Backend() != vks.ProviderSFU {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "video room is unavailable"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"room": meeting.Room})
}
