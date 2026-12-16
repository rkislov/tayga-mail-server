// SPDX-License-Identifier: Apache-2.0
package meetings

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/meetingmedia"
)

type recordingTransport struct {
	http.RoundTripper
	actions []string
	id      string
	fail    bool
}

func (f *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !strings.Contains(req.URL.Path, "/recordings/") {
		return f.RoundTripper.RoundTrip(req)
	}
	defer req.Body.Close()
	var cmd meetingmedia.RecordingCommand
	if err := json.NewDecoder(req.Body).Decode(&cmd); err != nil {
		return nil, err
	}
	id := path.Base(req.URL.Path)
	if req.Method != "PUT" || !cmd.Valid() || cmd.Layout != "speaker" || cmd.Screen != "separate" || f.id != "" && id != f.id {
		return nil, errors.New("invalid request or duplicate recording")
	}
	f.actions = append(f.actions, cmd.Action)
	f.id = id
	if f.fail {
		f.fail = false
		return nil, errors.New("lost acknowledgement")
	}
	status := map[string]string{"start": "recording", "stop": "processing", "status": "ready"}[cmd.Action]
	w := httptest.NewRecorder()
	_ = json.NewEncoder(w).Encode(meetingmedia.RecordingStatus{Status: status, Speech: true})
	return w.Result(), nil
}

func TestRecordingControl(t *testing.T) {
	s, ends := recoveryService(t, 50)
	host, r, h := recoveryRoom(t, s)
	other := Account{TenantID: host.TenantID, UserID: "attendee"}
	participant := recoveryJoin(t, s, other, r.id)
	transport := &recordingTransport{RoundTripper: ends[0]}
	s.nodes[0].client.HTTP.Transport = transport
	start := StateRequest{RecordingAction: "start", RecordingLayout: "speaker", RecordingScreen: "separate"}
	stop := StateRequest{RecordingAction: "stop"}
	owner := func(input StateRequest) State {
		t.Helper()
		st, err := s.Sync(t.Context(), host, r.id, h.Session, input)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	if _, err := s.Sync(t.Context(), host, r.id, h.Session, start); !errors.Is(err, ErrInvalid) {
		t.Fatal("disabled", err)
	}
	s.recordingEnabled = true
	s.beforeJoin = func(bool) error { return nil }
	for _, req := range []StateRequest{start, stop} {
		if _, err := s.Sync(t.Context(), other, r.id, participant.Session, req); !errors.Is(err, ErrInvalid) {
			t.Fatal("participant can control recording", err)
		}
	}
	if _, err := s.Sync(t.Context(), host, r.id, h.Session, StateRequest{RecordingAction: "start", RecordingLayout: "bad"}); !errors.Is(err, ErrInvalid) {
		t.Fatal("invalid layout", err)
	}
	st := owner(start)
	if !st.CanRecord || !st.Recording || st.RecordingID == "" || len(transport.actions) != 0 {
		t.Fatal("start must be reserved before external side effect")
	}
	restored, err := s.isolated(t.Context()).decodeClusterRoom(snapshotBytes(t, r), r.tenant, r.id, r.owner)
	if err != nil || !restored.record.Pending || restored.record.ID != st.RecordingID {
		t.Fatal("missing intent", err)
	}
	transport.fail = true
	if a := owner(StateRequest{}); !a.Recording || a.RecordingStatus != "unavailable" {
		t.Fatal("missing warning on lost start")
	}
	if a := owner(StateRequest{}); !a.Recording || !a.RecordingSpeech || a.RecordingStatus != "recording" || transport.id != st.RecordingID {
		t.Fatal("start not retried safely")
	}
	if a, err := s.Sync(t.Context(), other, r.id, participant.Session, StateRequest{}); err != nil || !a.Recording || !a.RecordingSpeech || a.CanRecord || a.RecordingStatus != "" || a.RecordingID != "" {
		t.Fatal("participant visibility", err)
	}
	transport.fail = true
	if a := owner(stop); !a.Recording || a.RecordingStatus != "unavailable" {
		t.Fatal("unknown stop was presented as stopped")
	}
	if a := owner(StateRequest{}); a.Recording || a.RecordingStatus != "processing" {
		t.Fatal("failed stop was not retried")
	}
	if a := owner(StateRequest{}); a.RecordingStatus != "ready" || a.RecordingID != st.RecordingID {
		t.Fatal("no final status")
	}
	if got := strings.Join(transport.actions, ","); got != "start,start,stop,stop,status" {
		t.Fatal("unexpected actions", got)
	}
	owner(start)
	if err := s.Leave(host, r.id, h.Session); err != nil || r.record.Pending || r.record.Status != "unavailable" {
		t.Fatal("orphaned reservation", err)
	}
}

func TestRecordingAdminPolicyAndSnapshot(t *testing.T) {
	cfg := config.MeetingsConfig{AutoRecord: true, Nodes: []config.MeetingNodeConfig{{URL: "https://local.test", Capacity: 25}}, MediaTokenEnv: "MEDIA"}
	if cfg.Validate() == nil {
		t.Fatal("automatic recording without explicit permission")
	}
	cfg.Recording = true
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	s, _ := recoveryService(t, 50, 50)
	s.recordingEnabled, s.autoRecord = true, true
	owner := Account{TenantID: "org", UserID: "host"}
	room, err := s.Create(owner, CreateOptions{Title: "Policy"})
	if err != nil {
		t.Fatal(err)
	}
	other := recoveryJoin(t, s, Account{TenantID: "org", UserID: "attendee"}, room.ID)
	r := s.rooms[room.ID]
	if r.record.ID != "" {
		t.Fatal("participant triggered automatic recording")
	}
	h := recoveryJoin(t, s, owner, room.ID)
	first := r.record
	if !first.Pending || !first.Automatic || first.Owner != h.Session || first.Part != 1 {
		t.Fatal("owner offer did not reserve recording")
	}
	restore := func() *meetingRoom {
		t.Helper()
		target := s.isolated(t.Context())
		if !target.autoRecord {
			t.Fatal("lost admin setting")
		}
		restored, e := target.decodeClusterRoom(snapshotBytes(t, r), r.tenant, r.id, r.owner)
		if e != nil || restored.record != r.record {
			t.Fatal("invalid intent snapshot", e)
		}
		return restored
	}
	restore()
	r.resumeRecording(other.Session, true)
	if r.record != first {
		t.Fatal("changed the archive on unrelated failure")
	}
	r.record.Pending = false
	if err = s.relocate(t.Context(), r, r.stage, map[*mediaNode]int{s.nodes[1]: 50}); err != nil {
		t.Fatal(err)
	}
	next := restore().record
	if next.ID == first.ID || next.GroupID != first.ID || next.StartedMS != first.StartedMS || next.Part != 2 || !next.Pending || !next.Automatic {
		t.Fatal("bad continuation")
	}
	recoveryOffer(t, s, owner, h)
	if r.record != next {
		t.Fatal("fresh offer replaced continuation")
	}
	r.record.Pending = false
	r.record.Stopping = true
	r.resumeRecording(h.Session, true)
	if r.record.Status == "recording" || r.record.Pending || r.record.Part != 2 {
		t.Fatal("resumed after an explicit stop")
	}
	if err = s.Leave(owner, room.ID, h.Session); err != nil {
		t.Fatal(err)
	}
	recoveryJoin(t, s, owner, room.ID)
	if r.record.Pending || r.record.Status == "recording" {
		t.Fatal("automatic restart on rejoin")
	}
	w, err := s.Create(owner, CreateOptions{Title: "Webinar", Webinar: true})
	if err != nil {
		t.Fatal(err)
	}
	s.nodes[0].unavailableUntil = time.Time{}
	viewer := recoveryJoin(t, s, Account{TenantID: owner.TenantID, UserID: "viewer"}, w.ID)
	if viewer.Slot != -1 || s.rooms[w.ID].record.ID != "" {
		t.Fatal("webinar viewer triggered automatic recording")
	}
	stage := recoveryJoin(t, s, owner, w.ID)
	r = s.rooms[w.ID]
	if stage.Slot != 0 || !r.record.Pending || !r.record.Automatic || r.record.Owner != stage.Session || !restore().webinar {
		t.Fatal("webinar organizer did not reserve recording")
	}
	r.record.Owner = viewer.Session
	if _, e := s.isolated(t.Context()).decodeClusterRoom(snapshotBytes(t, r), r.tenant, r.id, r.owner); e == nil {
		t.Fatal("restored a recording controlled by a viewer")
	}
}

func TestRecordingWebinarControl(t *testing.T) {
	s, nodes := recoveryService(t, 12, 12)
	host := Account{TenantID: "org", UserID: "host"}
	speaker := Account{TenantID: "org", UserID: "speaker", Email: "speaker@example.test"}
	viewer := Account{TenantID: "org", UserID: "viewer"}
	room, err := s.Create(host, CreateOptions{Title: "Webinar", Webinar: true, Speakers: []string{speaker.Email}})
	if err != nil {
		t.Fatal(err)
	}
	h := recoveryJoin(t, s, host, room.ID)
	p := recoveryJoin(t, s, speaker, room.ID)
	v := recoveryJoin(t, s, viewer, room.ID)
	if h.Slot != 0 || p.Slot != 1 || v.Slot != -1 {
		t.Fatal("wrong webinar roles")
	}
	r := s.rooms[room.ID]
	stage := &recordingTransport{RoundTripper: nodes[0]}
	s.nodes[0].client.HTTP.Transport = stage
	now := func(a Account, j Join, req StateRequest) (State, error) {
		t.Helper()
		return s.Sync(t.Context(), a, room.ID, j.Session, req)
	}
	start := StateRequest{RecordingAction: "start", RecordingLayout: "speaker", RecordingScreen: "separate"}
	stop := StateRequest{RecordingAction: "stop"}
	if _, err = now(host, h, start); !errors.Is(err, ErrInvalid) {
		t.Fatal("recording disabled by policy", err)
	}
	s.recordingEnabled = true
	channel := uint16(1)
	if _, err = now(host, h, StateRequest{AudioAssignment: &AudioAssignment{Target: "*", Send: &channel, Listen: &channel}}); !errors.Is(err, ErrInvalid) {
		t.Fatal("recording privileges must not enable webinar audio channels", err)
	}
	st, err := now(host, h, start)
	if err != nil || st.CanManageAudio || !st.CanRecord || !st.Recording || st.RecordingAutomatic || st.RecordingID == "" || st.RecordingID != stage.id || st.RecordingPart != 1 {
		t.Fatal("failed to start manual stage recording", err)
	}
	for i, a := range []Account{speaker, viewer} {
		j := []Join{p, v}[i]
		for _, command := range []StateRequest{start, stop} {
			if _, e := now(a, j, command); !errors.Is(e, ErrInvalid) {
				t.Fatal("non-owner controlled webinar recording", a.UserID, e)
			}
		}
		got, e := now(a, j, StateRequest{})
		if e != nil || !got.Recording || got.CanRecord || got.CanManageAudio || got.RecordingID != "" || got.RecordingStatus != "" || got.RecordingPart != 1 {
			t.Fatal("webinar recording indicator or access", a.UserID, e)
		}
	}
	restored, err := s.isolated(t.Context()).decodeClusterRoom(snapshotBytes(t, r), r.tenant, r.id, r.owner)
	if err != nil || !restored.webinar || restored.record != r.record {
		t.Fatal("lost webinar recording during coordinator restore", err)
	}
	if got, e := now(host, h, stop); e != nil || got.Recording || got.RecordingStatus != "processing" {
		t.Fatal("webinar recording not stopped", e)
	}
	if got, e := now(host, h, StateRequest{}); e != nil || got.RecordingStatus != "ready" || got.RecordingID != st.RecordingID || strings.Join(stage.actions, ",") != "start,stop,status" {
		t.Fatal("webinar recording not finalized", e)
	}
	t.Log("manual stage recording, organizer-only controls, speaker and viewer indicators, snapshot and stop verified")
}
