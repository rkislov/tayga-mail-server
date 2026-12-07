package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/notify"
	"github.com/tayga/tms/internal/sipserver"
	"github.com/tayga/tms/internal/storage"
)

func TestSIPVideoMeetingReuseAndAccess(t *testing.T) {
	f := newFileFixture(t)
	f.s.cfg.VKS = config.VKSConfig{Enabled: true, Provider: "tayga_sfu"}
	f.s.SetMeetings(&meetings.Service{})
	f.s.SetNotify(notify.NewHub())
	const room = "tms-9e24146a89cb4dd193ca5f85d299ca6a"
	open := func(userID, peerID, state, callID string, status int) {
		t.Helper()
		user, err := f.s.store.GetUserByID(t.Context(), userID)
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/api/v1/sip/web", nil)
		request = request.WithContext(t.Context())
		call := &sipserver.WebCallState{ID: "phone-leg", State: state, VideoRoom: room, VideoPeer: peerID}
		f.s.startSIPVideoMeeting(recorder, request, user, sipserver.WebState{Available: true, Call: call}, callID)
		if recorder.Code != status || (status == http.StatusOK && !strings.Contains(recorder.Body.String(), room)) {
			t.Fatalf("unexpected video transition status %d: %s", recorder.Code, recorder.Body)
		}
	}
	open(f.users[0], f.users[1], "ringing", "phone-leg", http.StatusConflict)
	open(f.users[0], f.users[1], "active", "other-leg", http.StatusConflict)
	open(f.users[0], "", "active", "phone-leg", http.StatusConflict)
	open(f.users[0], f.users[1], "active", "phone-leg", http.StatusOK)
	open(f.users[1], f.users[0], "active", "phone-leg", http.StatusOK)
	open(f.users[0], f.users[2], "active", "phone-leg", http.StatusConflict)
	for _, user := range []int{0, 1} {
		f.call(user, http.MethodPost, "/api/v1/vks/join/"+room, "", http.StatusOK)
	}
	f.call(2, http.MethodPost, "/api/v1/vks/join/"+room, "", http.StatusNotFound)
	if notices := f.s.notify.Recent(f.users[1], 10); len(notices) != 1 || notices[0].Href != "vks?room="+room {
		t.Fatalf("expected one invitation to the SIP peer, got %+v", notices)
	}
	if len(f.s.notify.Recent(f.users[0], 10)) != 0 || len(f.s.notify.Recent(f.users[2], 10)) != 0 {
		t.Fatal("duplicate invitation or unrelated account received a notification")
	}
	var encoded map[string]any
	raw, err := json.Marshal(sipserver.WebCallState{VideoRoom: room, VideoPeer: storage.NewID()})
	if err != nil || json.Unmarshal(raw, &encoded) != nil || encoded["video_room"] != room || len(encoded) != 5 {
		t.Fatalf("unexpected web phone JSON fields: %+v", encoded)
	}
}
