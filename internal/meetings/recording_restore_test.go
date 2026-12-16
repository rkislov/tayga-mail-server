// SPDX-License-Identifier: Apache-2.0
package meetings

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/meetingmedia"
)

type restoreTransport struct {
	http.RoundTripper
	restore func(*http.Request) (*http.Response, error)
}

func (t restoreTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.Contains(req.URL.Path, "/restore-recording/") {
		defer req.Body.Close()
		return t.restore(req)
	}
	return t.RoundTripper.RoundTrip(req)
}

func TestRestoreRecordingStopDuringSecondOutage(t *testing.T) {
	s, nodes := recoveryService(t, 50, 50, 50)
	s.recordingEnabled = true
	host, r, h := recoveryRoom(t, s)
	s.beforeJoin = func(bool) error { return nil }
	boot := uuid.NewString()
	for _, n := range s.nodes {
		n.client.Generation, n.client.Incarnation = 5, boot
	}
	r.record = newRecording(h.Session, "grid", "combined", true)
	r.record.Pending, r.record.Speech = false, true
	first := r.record.ID
	nodes[0].down = true
	st, err := s.Sync(t.Context(), host, r.id, h.Session, StateRequest{})
	if err != nil || !st.Reconnect || !st.RecordingSpeech || !r.record.Pending || r.stage != s.nodes[1] ||
		len(r.restores) != 1 || r.restores[0].ID != first || r.restores[0].Part != 1 {
		t.Fatal("first failover did not preserve the abandoned part", err)
	}
	second := r.record.ID
	recoveryOffer(t, s, host, h)
	// No successful start or status of the second part before stop.
	nodes[1].down = true
	st, err = s.Sync(t.Context(), host, r.id, h.Session, StateRequest{RecordingAction: "stop"})
	if err != nil || !st.Reconnect || st.Recording || r.record.Pending || r.record.ID != second || r.record.Status != "unavailable" {
		t.Fatal("stop was lost during failover", err)
	}
	restored, err := s.isolated(t.Context()).decodeClusterRoom(snapshotBytes(t, r), r.tenant, r.id, r.owner)
	if err != nil || len(restored.restores) != 2 || restored.restores[0].ID != first || restored.restores[1].ID != second ||
		restored.restores[1].GroupID != first || restored.restores[1].Part != 2 || !restored.record.Speech {
		t.Fatal("the second outage lost a pending recovery", err)
	}
}

func TestRestoreRecordingCommitRetryAndTakeover(t *testing.T) {
	s, _ := recoveryService(t, 50)
	_, r, h := recoveryRoom(t, s)
	r.record = newRecording(h.Session, "grid", "combined", false)
	r.record.Pending = false
	first := r.record.ID
	r.resumeRecording(h.Session, true)
	now := time.Now().Truncate(time.Millisecond)
	boot := uuid.NewString()
	calls := 0
	s.nodes[0].client.HTTP.Transport = restoreTransport{restore: func(req *http.Request) (*http.Response, error) {
		var cmd meetingmedia.RestoreCapture
		if req.Method != http.MethodPut || path.Base(req.URL.Path) != first || json.NewDecoder(req.Body).Decode(&cmd) != nil ||
			cmd.GroupID != first || cmd.Part != 1 || cmd.Scope != meetingmedia.ArchiveScope(r.tenant, r.owner, r.id) {
			t.Error("invalid restore request")
		}
		calls++
		w := httptest.NewRecorder()
		for _, k := range []string{meetingmedia.GenerationHeader, meetingmedia.IncarnationHeader} {
			w.Header().Set(k, req.Header.Get(k))
		}
		switch calls {
		case 1:
			return nil, errors.New("lost acknowledgement")
		case 2:
			w.WriteHeader(http.StatusNotFound)
		case 3:
			w.WriteHeader(http.StatusPreconditionFailed)
		default:
			if w.Header().Get(meetingmedia.GenerationHeader) != "8" || w.Header().Get(meetingmedia.IncarnationHeader) != boot {
				t.Error("retry used the previous generation")
			}
			w.WriteHeader(http.StatusAccepted)
		}
		return w.Result(), nil
	}}
	step := func(at time.Time, takeover bool, expected int) {
		t.Helper()
		one := s.isolated(t.Context())
		one.beforeJoin = func(bool) error { return nil }
		one.nodes[0].client.Incarnation, one.nodes[0].client.Generation = boot, 7
		if takeover {
			one.nodes[0].client.Generation++
		}
		restored, err := one.decodeClusterRoom(snapshotBytes(t, r), r.tenant, r.id, r.owner)
		if err != nil {
			t.Fatal(err)
		}
		r = restored
		before := calls
		one.scheduleRestores(t.Context(), r, at, takeover, r.ackRestore)
		if calls != before || len(one.afterCommit) != expected {
			t.Fatal("restore before commit or unexpected number of deliveries")
		}
		for _, send := range one.afterCommit {
			send()
		}
		if calls != before+expected {
			t.Fatal("delivery did not run")
		}
	}
	step(now, false, 1)
	if len(r.restores) != 1 || !nextRoomCheck(r, now).Equal(now.Add(15*time.Second)) {
		t.Fatal("missing sweep deadline after lost acknowledgement")
	}
	step(now.Add(time.Second), false, 0)
	step(now.Add(15*time.Second), false, 1)
	step(now.Add(45*time.Second), false, 1)
	if len(r.restores) != 1 {
		t.Fatal("404 or stale generation discarded pending recovery")
	}
	boot = uuid.NewString()
	step(now.Add(46*time.Second), true, 1)
	if len(r.restores) != 0 {
		t.Fatal("confirmed recovery still pending")
	}
	step(now.Add(time.Hour), false, 0)
}

func TestRestoreRecordingStandaloneMaintenance(t *testing.T) {
	s, nodes := recoveryService(t, 50, 50)
	s.recordingEnabled = true
	host, r, h := recoveryRoom(t, s)
	r.record = newRecording(h.Session, "grid", "combined", false)
	r.record.Pending = false
	nodes[0].down = true
	var count atomic.Int32
	attempt := make(chan struct{}, 2)
	s.nodes[1].client.HTTP.Transport = restoreTransport{RoundTripper: nodes[1], restore: func(req *http.Request) (*http.Response, error) {
		attempt <- struct{}{}
		if count.Add(1) == 1 {
			return nil, errors.New("lost acknowledgement")
		}
		w := httptest.NewRecorder()
		w.WriteHeader(http.StatusAccepted)
		return w.Result(), nil
	}}
	st, err := s.Sync(t.Context(), host, r.id, h.Session, StateRequest{})
	if err != nil || !st.Reconnect {
		t.Fatal("failed to move owner", err)
	}
	select {
	case <-attempt:
	case <-time.After(2 * time.Second):
		t.Fatal("no immediate standalone delivery")
	}
	s.reap(time.Now().Add(16*time.Second), false)
	deadline := time.Now().Add(2 * time.Second)
	for {
		s.mu.Lock()
		n := len(r.restores)
		s.mu.Unlock()
		if n == 0 && count.Load() == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("standalone sweep did not recover without another poll")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestRestoreRecordingSnapshotValidation(t *testing.T) {
	s, _ := recoveryService(t, 50)
	_, r, h := recoveryRoom(t, s)
	r.record = newRecording(h.Session, "grid", "combined", false)
	r.resumeRecording(h.Session, true)
	old := r.restores[0]
	for _, bad := range [][]restorePart{
		{old, old},
		{{ID: "../file", GroupID: old.ID, Part: 2}},
		{{ID: r.record.ID, GroupID: old.ID, Part: 2}},
		{{ID: old.ID, GroupID: old.ID, Part: 1, Backoff: 255, RetryMS: 1}},
		{{ID: old.ID, GroupID: old.ID, Part: 1, RetryMS: -1}},
	} {
		r.restores = bad
		if _, err := s.isolated(t.Context()).decodeClusterRoom(snapshotBytes(t, r), r.tenant, r.id, r.owner); !errors.Is(err, errClusterSnapshot) {
			t.Fatal("accepted inconsistent restore intent", bad, err)
		}
	}
}
