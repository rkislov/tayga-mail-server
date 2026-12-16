// SPDX-License-Identifier: Apache-2.0
package meetings

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/meetingmedia"
)

// Keep the real HTTP client protocol, including the distinction between an
// acknowledged missing peer and a plain 404 from an incompatible server.
type recoveryTransport struct {
	mu                            sync.Mutex
	down, missPut, omitAck        bool
	capacity, busy, calls, checks int
	peers                         map[string]meetingmedia.Offer
	deleted                       chan string
}

func (f *recoveryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if req.Body != nil {
		defer req.Body.Close()
	}
	f.calls++
	if req.URL.Path == "/healthz" {
		f.checks++
	}
	if f.down {
		return nil, errors.New("test SFU offline")
	}
	w := httptest.NewRecorder()
	if req.URL.Path == "/healthz" {
		_ = json.NewEncoder(w).Encode(meetingmedia.Health{Ready: true, Capacity: f.capacity, Peers: f.busy + len(f.peers)})
		return w.Result(), nil
	}
	if !f.omitAck {
		for _, k := range []string{meetingmedia.GenerationHeader, meetingmedia.IncarnationHeader} {
			if v := req.Header.Get(k); v != "" {
				w.Header().Set(k, v)
			}
		}
	}
	id := path.Base(req.URL.Path)
	_, exists := f.peers[id]
	switch req.Method {
	case http.MethodPost:
		var offer meetingmedia.Offer
		switch {
		case exists:
			w.WriteHeader(http.StatusConflict)
		case json.NewDecoder(req.Body).Decode(&offer) != nil || offer.SDP == "":
			w.WriteHeader(http.StatusBadRequest)
		default:
			f.peers[id] = offer
			_ = json.NewEncoder(w).Encode(meetingmedia.Answer{SDP: "answer"})
		}
	case http.MethodPut:
		switch {
		case id == "generation":
			w.WriteHeader(http.StatusNoContent)
		case f.missPut:
			f.missPut = false
			w.WriteHeader(http.StatusServiceUnavailable)
		case !exists:
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	case http.MethodDelete:
		delete(f.peers, id)
		f.deleted <- id
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
	return w.Result(), nil
}

func recoveryService(t *testing.T, capacity ...int) (*Service, []*recoveryTransport) {
	t.Helper()
	s := snapshotService(t)
	s.nodes = nil
	var endpoints []*recoveryTransport
	for i, limit := range capacity {
		f := &recoveryTransport{capacity: limit, peers: map[string]meetingmedia.Offer{}, deleted: make(chan string, 10)}
		client := meetingmedia.Client{Origin: fmt.Sprintf("https://sfu-%d.test", i), Token: "test-token", HTTP: &http.Client{Transport: f}}
		s.nodes = append(s.nodes, &mediaNode{client: client, capacity: limit})
		endpoints = append(endpoints, f)
	}
	return s, endpoints
}

func recoveryJoin(t *testing.T, s *Service, a Account, id string) Join {
	t.Helper()
	j, err := s.Join(a, id)
	if err != nil {
		t.Fatal(err)
	}
	recoveryOffer(t, s, a, j)
	return j
}

func recoveryOffer(t *testing.T, s *Service, a Account, j Join) {
	t.Helper()
	if answer, err := s.Negotiate(t.Context(), a, j.Room.ID, j.Session, "offer"); err != nil || answer != "answer" {
		t.Fatalf("negotiation for slot %d: %q, %v", j.Slot, answer, err)
	}
}

func recoveryRoom(t *testing.T, s *Service) (Account, *meetingRoom, Join) {
	t.Helper()
	a := Account{TenantID: "t", UserID: "host"}
	room, err := s.Create(a, CreateOptions{Title: "Recovery"})
	if err != nil {
		t.Fatal(err)
	}
	return a, s.rooms[room.ID], recoveryJoin(t, s, a, room.ID)
}

func TestRecoveryKeepsRoomWithoutSafeReplacement(t *testing.T) {
	for _, failure := range []string{"transient PUT", "no healthy spare", "spare busy", "spare reserved"} {
		t.Run(failure, func(t *testing.T) {
			s, nodes := recoveryService(t, 20, 20)
			a, r, j := recoveryRoom(t, s)
			p := r.members[j.Session]
			nodes[0].down = true
			switch failure {
			case "transient PUT":
				nodes[0].down, nodes[0].missPut = false, true
			case "no healthy spare":
				nodes[1].down = true
			case "spare busy":
				nodes[1].busy = 1
			case "spare reserved":
				s.nodes[1].reserved = 1
			}
			lease := p.expires
			state, err := s.Sync(t.Context(), a, r.id, j.Session, StateRequest{})
			if !errors.Is(err, ErrUnavailable) || state.Reconnect || nodes[0].checks == 0 {
				t.Fatalf("missing health check or false success: %+v %v", state, err)
			}
			if r.members[j.Session] != p || p.expires != lease || r.ready != 1 || !p.ready || p.reconnect || p.ctx.Err() != nil ||
				r.stage != s.nodes[0] || p.node != r.stage || r.stage.reserved != 20 || len(nodes[1].peers) != 0 {
				t.Fatal("unsuccessful recovery changed the binding, room or lease")
			}
			nodes[0].down = false
			if state, err = s.Sync(t.Context(), a, r.id, j.Session, StateRequest{}); err != nil || state.Reconnect || len(state.Participants) != 1 {
				t.Fatalf("original peer did not resume: %+v %v", state, err)
			}
		})
	}
}

func TestRecoveryMissingPeerRequiresAcknowledgement(t *testing.T) {
	s, nodes := recoveryService(t, 20, 20)
	node := s.nodes[0]
	node.client.Generation, node.client.Incarnation = 9, uuid.NewString()
	a, r, j := recoveryRoom(t, s)
	f := nodes[0]
	delete(f.peers, j.Session)
	f.omitAck = true
	if _, err := s.Sync(t.Context(), a, r.id, j.Session, StateRequest{}); !errors.Is(err, ErrUnavailable) || r.ready != 1 {
		t.Fatalf("plain 404 was treated as confirmed loss: %v", err)
	}
	f.omitAck = false
	for range 2 {
		state, err := s.Sync(t.Context(), a, r.id, j.Session, StateRequest{})
		if err != nil || !state.Reconnect || len(state.ICEServers) != 1 || r.ready != 0 || r.stage != node || node.reserved != 20 {
			t.Fatalf("failed to preserve an acknowledged lost session: %+v, %v", state, err)
		}
	}
	recoveryOffer(t, s, a, j)
	if r.ready != 1 || len(f.peers) != 1 || r.slots[j.Slot].id != j.Session || len(nodes[1].peers) != 0 {
		t.Fatal("reconnect changed identity or created extra peers")
	}
}

func TestRecoverySecondFailureAndRetry(t *testing.T) {
	s, nodes := recoveryService(t, 500, 500, 500)
	s.roomCapacity = 500
	s.joinKey = "one stable join"
	a, r, j := recoveryRoom(t, s)
	nodes[0].down = true
	for i := 1; i <= 2; i++ {
		state, err := s.Sync(t.Context(), a, r.id, j.Session, StateRequest{})
		if err != nil || !state.Reconnect || len(state.ICEServers) != 1 || state.Room.Participants != 0 {
			t.Fatalf("attempt %d: no reconnect state: %+v %v", i, state, err)
		}
		p := r.members[j.Session]
		if p == nil || p.negotiating || !p.reconnect || p.ready || r.slots[j.Slot] != p || r.byUser[a.UserID] != p ||
			r.stage != s.nodes[i] || p.node != r.stage || r.stage.reserved != 500 || s.nodes[i-1].reserved != 0 {
			t.Fatalf("attempt %d: broken reservation or session after failover", i)
		}
		before := nodes[i].calls
		for _, foreign := range []Account{{TenantID: "t", UserID: "other"}, {TenantID: "other", UserID: "host"}} {
			if _, err := s.Sync(t.Context(), foreign, r.id, j.Session, StateRequest{Restart: true}); !errors.Is(err, ErrNotFound) {
				t.Fatalf("foreign reconnect state: %v", err)
			}
			if _, err := s.Negotiate(t.Context(), foreign, r.id, j.Session, "offer"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("foreign negotiation: %v", err)
			}
		}
		if nodes[i].calls != before {
			t.Fatal("unauthorized request reached SFU")
		}
		if retry, err := s.Join(a, r.id); err != nil || retry.Session != j.Session || retry.Slot != j.Slot || len(r.members) != 1 {
			t.Fatalf("attempt %d: join retry allocated a duplicate seat: %v", i, err)
		}
		if i == 1 {
			nodes[1].down = true
			if _, err := s.Negotiate(t.Context(), a, r.id, j.Session, "offer"); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("lost replacement confirmed an offer: %v", err)
			}
		}
	}
	recoveryOffer(t, s, a, j)
	if _, err := s.Negotiate(t.Context(), a, r.id, j.Session, "offer"); !errors.Is(err, ErrConflict) {
		t.Fatalf("replayed offer: %v", err)
	}
	if state, err := s.Sync(t.Context(), a, r.id, j.Session, StateRequest{}); err != nil || state.Reconnect || r.ready != 1 ||
		len(state.Participants) != 1 || state.Participants[0].ID != j.Session || len(nodes[2].peers) != 1 || nodes[2].peers[j.Session].StageSize != 500 {
		t.Fatalf("failed to recover at third SFU: %+v %v", state, err)
	}
}

func TestRecoveryWebinarMovesStageAndEdgesTogether(t *testing.T) {
	s, nodes := recoveryService(t, 6, 6, 6, 6)
	host := Account{TenantID: "t", UserID: "host", Email: "host@example.test"}
	speaker := Account{TenantID: "t", UserID: "speaker", Email: "a@example.test"}
	viewer := Account{TenantID: "t", UserID: "viewer"}
	room, err := s.Create(host, CreateOptions{Title: "Recovery", Webinar: true, Speakers: []string{
		speaker.Email, "b@example.test", "c@example.test", "d@example.test", "e@example.test",
	}})
	if err != nil {
		t.Fatal(err)
	}
	r := s.rooms[room.ID]
	h := recoveryJoin(t, s, host, r.id)
	p := recoveryJoin(t, s, speaker, r.id)
	v := recoveryJoin(t, s, viewer, r.id)
	if h.Slot != 0 || p.Slot != 1 || v.Slot != -1 || s.nodes[0].reserved != 6 || s.nodes[1].used != 1 {
		t.Fatal("incorrect initial webinar placement")
	}
	nodes[0].down = true
	state, err := s.Sync(t.Context(), host, r.id, h.Session, StateRequest{})
	if err != nil || !state.Reconnect || r.ready != 0 || r.stage != s.nodes[2] || r.stage.reserved != 6 || s.nodes[3].used != 1 ||
		s.nodes[0].reserved != 0 || s.nodes[1].used != 0 || r.members[v.Session].node != s.nodes[3] {
		t.Fatalf("incomplete webinar relocation: %v", err)
	}
	select {
	case id := <-nodes[1].deleted:
		if id != v.Session {
			t.Fatalf("wrong released viewer: %s", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("old edge still subscribed to the lost stage")
	}
	recoveryOffer(t, s, host, h)
	recoveryOffer(t, s, speaker, p)
	recoveryOffer(t, s, viewer, v)
	edge := nodes[3].peers[v.Session]
	if r.ready != 3 || len(r.members) != 3 || r.slots[0].id != h.Session || r.slots[1].id != p.Session ||
		edge.Upstream != r.stage.client.Origin || edge.Slot != -1 || edge.StageSize != meetingmedia.WebinarStageSize {
		t.Fatal("webinar did not retain stage identities or downstream source")
	}
}
