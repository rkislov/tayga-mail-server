// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/meetingmedia"
)

func TestInventoryClientDetectsRestart(t *testing.T) {
	n := generationNode(t)
	api := httptest.NewTLSServer(n)
	defer api.Close()
	id := uuid.NewString()
	c := meetingmedia.Client{Origin: api.URL, Token: n.token, HTTP: api.Client(), Generation: 7, Incarnation: uuid.NewString()}
	if err := c.Advance(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if inv, err := c.Inventory(t.Context(), id); err != nil || len(inv.Peers) != 0 {
		t.Fatalf("known empty room: %+v %v", inv, err)
	}
	// A replacement SFU has no mark. Reading it cannot reinstall the mark.
	restarted := generationNode(t)
	spare := httptest.NewTLSServer(restarted)
	defer spare.Close()
	c.Origin, c.HTTP = spare.URL, spare.Client()
	if _, err := c.Inventory(t.Context(), id); !errors.Is(err, meetingmedia.ErrGeneration) {
		t.Fatalf("SFU restart looked like an empty room: %v", err)
	}
	restarted.mu.Lock()
	defer restarted.mu.Unlock()
	if len(restarted.generations) != 0 {
		t.Fatal("inventory claim hid a lost generation")
	}
}

func TestInventoryIsReadOnlyAndScoped(t *testing.T) {
	n := generationNode(t)
	id := uuid.NewString()
	path := id + "/inventory"
	g := commandGeneration{2, uuid.New()}
	check := func(gen commandGeneration, status int) *httptest.ResponseRecorder {
		t.Helper()
		res := n.testCommand("GET", path, gen, nil)
		ack, valid := readGeneration(res.Header())
		if !valid || res.Code != status || res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("inventory status %d, want %d", res.Code, status)
		}
		if status == http.StatusOK {
			if ack != gen || res.Header().Get("Content-Type") != "application/json" {
				t.Fatal("missing generation acknowledgement or content type")
			}
		} else if ack.number != 0 || res.Body.Len() != 0 {
			t.Fatal("unconfirmed inventory leaked a room or acknowledged a generation")
		}
		return res
	}
	req := httptest.NewRequest("GET", meetingmedia.Path+path, nil)
	g.acknowledge(req.Header)
	res := httptest.NewRecorder()
	n.ServeHTTP(res, req)
	if res.Code != http.StatusUnauthorized {
		t.Fatal("anonymous inventory request succeeded")
	}
	req.Header.Set("Authorization", "Bearer "+n.token)
	req.Header.Del(meetingmedia.IncarnationHeader)
	res = httptest.NewRecorder()
	n.ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest {
		t.Fatal("malformed generation accepted")
	}
	check(g, 404)
	if len(n.generations) != 0 {
		t.Fatal("inventory installed a missing generation")
	}
	expectCommand(t, n, "PUT", id+"/generation", g, 204)
	mark := n.generations[id]
	empty := check(g, 200)
	var inventory meetingmedia.Inventory
	if err := json.Unmarshal(empty.Body.Bytes(), &inventory); err != nil || inventory.Peers == nil || len(inventory.Peers) != 0 || len(n.rooms) != 0 {
		t.Fatal("empty inventory was not [] or created a room")
	}

	room, err := n.getRoom(id, "", 2)
	if err != nil {
		t.Fatal(err)
	}
	room.upstream = "https://private.example.test"
	ready := establishedPeer(t, "20000000-0000-4000-8000-000000000001")
	ready.slot = -1
	pending := &peer{id: "10000000-0000-4000-8000-000000000002", slot: 1}
	room.peers[ready.id], room.peers[pending.id] = ready, pending
	n.peers = 2
	expires, keepUntil := ready.expires, room.keepUntil
	for _, bad := range []commandGeneration{{}, {1, g.boot}, {2, uuid.New()}, {3, uuid.New()}} {
		check(bad, 412)
	}
	res = check(g, 200)
	if err := json.Unmarshal(res.Body.Bytes(), &inventory); err != nil {
		t.Fatal(err)
	}
	want := []meetingmedia.InventoryPeer{{ID: pending.id, Slot: 1, Ready: false}, {ID: ready.id, Slot: -1, Ready: true}}
	if !slices.Equal(inventory.Peers, want) {
		t.Fatalf("incorrect inventory: %+v", inventory.Peers)
	}
	// Check the wire shape too. Decoding a typed struct ignores extra fields.
	var fields map[string][]map[string]json.RawMessage
	if err := json.Unmarshal(res.Body.Bytes(), &fields); err != nil || len(fields) != 1 || len(fields["peers"]) != 2 {
		t.Fatal("unexpected inventory properties")
	}
	for _, p := range fields["peers"] {
		if len(p) != 3 || p["id"] == nil || p["ready"] == nil || p["slot"] == nil {
			t.Fatal("unexpected peer metadata")
		}
	}
	if n.generations[id] != mark || room.keepUntil != keepUntil || ready.expires != expires || n.peers != 2 {
		t.Fatal("read changed runtime state")
	}
	health := httptest.NewRequest("GET", "/healthz", nil)
	health.Header.Set("Authorization", "Bearer "+n.token)
	res = httptest.NewRecorder()
	n.ServeHTTP(res, health)
	var capabilities struct {
		Inventory bool `json:"generation_inventory"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &capabilities); err != nil || !capabilities.Inventory {
		t.Fatal("SFU omitted inventory capability")
	}
}

func TestInventoryConcurrentHandover(t *testing.T) {
	n := generationNode(t)
	id := uuid.NewString()
	first, next := commandGeneration{1, uuid.New()}, commandGeneration{2, uuid.New()}
	expectCommand(t, n, "PUT", id+"/generation", first, 204)
	room, err := n.getRoom(id, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	pending := &peer{id: uuid.NewString()}
	room.peers[pending.id] = pending
	n.peers = 1
	// A barrier removes the pending offer atomically with the generation.
	// Readers must only see a complete old or new snapshot, or a rejection.
	var workers sync.WaitGroup
	gate := make(chan struct{})
	for range 32 {
		for _, g := range []commandGeneration{first, next} {
			workers.Go(func() {
				<-gate
				res := n.testCommand("GET", id+"/inventory", g, nil)
				if res.Code == 412 {
					return
				}
				var snapshot meetingmedia.Inventory
				ack, valid := readGeneration(res.Header())
				want := 0
				if g == first {
					want = 1
				}
				if res.Code != 200 || !valid || ack != g || json.Unmarshal(res.Body.Bytes(), &snapshot) != nil || len(snapshot.Peers) != want {
					t.Errorf("mixed inventory at generation %d", g.number)
				}
			})
		}
	}
	close(gate)
	expectCommand(t, n, "PUT", id+"/generation", next, 204)
	workers.Wait()
	if n.generations[id].commandGeneration != next || n.peers != 0 {
		t.Fatal("handover did not complete")
	}
}
