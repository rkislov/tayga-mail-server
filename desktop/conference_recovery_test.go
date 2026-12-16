package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func TestConferenceLargePages(t *testing.T) {
	var roster meetingState
	roster.Room.Participants = 500
	for i := range 500 {
		roster.Participants = append(roster.Participants, participant{Slot: i, ID: fmt.Sprint(i), Name: "User", Mic: true})
	}
	var requested atomic.Pointer[[]int]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Subscriptions []int }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Subscriptions == nil || len(in.Subscriptions) > 6 {
			t.Errorf("invalid selection: %v", in)
		}
		requested.Store(&in.Subscriptions)
		_ = json.NewEncoder(w).Encode(roster)
	}))
	defer srv.Close()
	c := newClient(t.Context(), nil, account{Origin: srv.URL})
	for _, own := range []int{0, 3, 499} {
		m := &conference{c: c, path: "/test", slot: own}
		m.admitted.Room.Stage = 500
		seen := map[string]bool{}
		for page := 0; page < 84; page++ {
			m.page.Store(int32(page))
			st, err := m.pollState(t.Context())
			if err != nil || st.page != page || st.pages != 84 || len(st.Participants) > 7 {
				t.Fatalf("page %d: %v, %d", page, err, st.pages)
			}
			slots := *requested.Load()
			if slices.Contains(slots, own) {
				t.Fatal("self subscription")
			}
			for _, person := range st.Participants {
				if person.Slot == own {
					continue
				}
				if person.Slot < 0 || person.Slot > 6 || seen[person.ID] {
					t.Fatal("bad remote mapping")
				}
				seen[person.ID] = true
			}
		}
		if len(seen) != 499 {
			t.Fatalf("saw %d", len(seen))
		}
	}
}

func TestConferenceRecoverySameSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	var settings webrtc.SettingEngine
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	remote, err := webrtc.NewAPI(webrtc.WithSettingEngine(settings)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/participants/current/state":
			var in struct{ Restart, Mic, Camera bool }
			if json.NewDecoder(r.Body).Decode(&in) != nil || !in.Restart || in.Mic || in.Camera {
				t.Error("capture not stopped")
			}
			calls.Add(1)
			_ = json.NewEncoder(w).Encode(meetingState{Reconnect: true})
		case "/participants/current/offer":
			var desc webrtc.SessionDescription
			if json.NewDecoder(r.Body).Decode(&desc) != nil {
				t.Error("no SDP")
				return
			}
			desc.Type = webrtc.SDPTypeOffer
			if err := remote.SetRemoteDescription(desc); err != nil {
				t.Error(err)
				return
			}
			answer, err := remote.CreateAnswer(nil)
			if err != nil {
				t.Error(err)
				return
			}
			gathered := webrtc.GatheringCompletePromise(remote)
			if err = remote.SetLocalDescription(answer); err != nil {
				t.Error(err)
				return
			}
			select {
			case <-gathered:
			case <-ctx.Done():
				return
			}
			calls.Add(1)
			_ = json.NewEncoder(w).Encode(remote.LocalDescription())
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()
	c := newClient(ctx, nil, account{Origin: srv.URL})
	old := &conference{c: c, path: "/participants/current", slot: 499}
	old.admitted.Slot, old.admitted.Room.Stage = 499, 500
	old.page.Store(43)
	old.mic.Store(true)
	old.camera.Store(true)
	next, err := old.recoverPeer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer next.pc.Close()
	if next.slot != 499 || next.path != old.path || next.page.Load() != 43 || next.mic.Load() || next.camera.Load() || calls.Load() != 2 || len(next.pc.GetTransceivers()) != 105 {
		t.Fatal("wrong session, capture, or number of transceivers after recovery")
	}
}

func TestConferenceTransientPollDoesNotRestart(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Restart bool }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Restart {
			t.Error("unexpected restart")
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(meetingState{})
	}))
	defer srv.Close()
	m := &conference{c: newClient(t.Context(), nil, account{Origin: srv.URL}), path: "/test"}
	if state, err := m.pollWithRetry(t.Context()); err != nil || state.Reconnect || calls.Load() != 2 {
		t.Fatalf("calls=%d, error %v", calls.Load(), err)
	}
}

func TestConferenceGridAndSpeakerSelection(t *testing.T) {
	m := &conference{slot: 17, pollNow: make(chan struct{}, 1)}
	m.admitted.Room.Stage = 500
	all := make([]participant, 500)
	for i := range all {
		all[i] = participant{ID: fmt.Sprint(i), Slot: i, Camera: i >= 400, Screen: i == 250}
	}
	compact, _, _ := m.selection(all, 0, "499")
	if len(compact) != 6 || compact[0].Slot != 250 || compact[1].Slot != 499 {
		t.Fatal("missing screen or speaker", compact)
	}
	for _, layout := range []int{50, 100} {
		m.setLayout(layout)
		seen := map[int]bool{}
		for page := 0; ; page++ {
			m.page.Store(int32(page))
			list, position, pages := m.selection(all, layout, "499")
			if position != page || len(list) > layout || layout == 50 && len(list) > 49 {
				t.Fatalf("invalid page %d of %d", position, pages)
			}
			if layout == 100 && page == 0 && len(list) != 100 {
				t.Fatal("first 100")
			}
			for lane, p := range list {
				if seen[p.Slot] || p.Slot == m.slot || m.displaySlot(lane) == m.slot || layout == 100 && page == 0 && !p.Camera {
					t.Fatal(layout, page, p)
				}
				seen[p.Slot] = true
			}
			if page+1 == pages {
				break
			}
		}
		if len(seen) != 499 {
			t.Fatal(layout, len(seen))
		}
	}
	m.audio.push(0, []int16{1234})
	m.switching.Store(true)
	m.reconcile([]participant{{Slot: 100, ID: "old", Mic: true}}, nil, stream{-1, false})
	m.confirmPage()
	if len(m.audio.queue[0]) != 1 {
		t.Fatal("page change interrupted room mix")
	}
}
