// SPDX-License-Identifier: Apache-2.0
package meetings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/tayga/tms/internal/meetingmedia"
)

// A single-command service has no background goroutines or other rooms.
func snapshotService(t *testing.T) *Service {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	s := &Service{ctx: ctx, cancel: cancel, rooms: make(map[string]*meetingRoom), roomCapacity: Capacity,
		turnURLs: []string{"turn:turn.test"}, turnSecret: []byte("private-turn-key")}
	for _, origin := range []string{"https://stage.test", "https://edge.test"} {
		s.nodes = append(s.nodes, &mediaNode{client: meetingmedia.Client{Origin: origin, Token: "private-http-key"}, capacity: 50})
	}
	return s
}

func snapshotBytes(t *testing.T, r *meetingRoom) []byte {
	t.Helper()
	wire, err := encodeClusterRoom(r)
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

func TestClusterSnapshotBackoffAcrossCommands(t *testing.T) {
	service := snapshotService(t)
	first := service.isolated(t.Context())
	first.nodes[0].used = 8
	until := time.Now().Add(5 * time.Second)
	first.nodes[0].onUnavailable(until)
	first.nodes[0].onUnavailable(until.Add(-time.Second))
	second := service.isolated(t.Context())
	if !second.nodes[0].unavailableUntil.Equal(until) || second.nodes[0].used != 0 || second.selectNode(1) != second.nodes[1] {
		t.Fatal("expected only the failed SFU's backoff to survive")
	}
}

func TestClusterSnapshotWebinarAndLobby(t *testing.T) {
	s := snapshotService(t)
	host := Account{TenantID: "org", UserID: "host"}
	speaker := Account{TenantID: "org", UserID: "speaker", Email: "speaker@example.test"}
	room, err := s.Create(host, CreateOptions{Title: "Конференция", Webinar: true, Speakers: []string{speaker.Email}})
	if err != nil {
		t.Fatal(err)
	}
	r := s.rooms[room.ID]
	s.joinKey = "host-retry"
	joined, err := s.Join(host, r.id)
	if err != nil {
		t.Fatal(err)
	}
	s.joinKey = ""
	if _, err := s.Join(speaker, r.id); err != nil {
		t.Fatal(err)
	}
	r.ready = 1
	r.byUser[host.UserID].ready = true
	r.byUser[host.UserID].state = MediaState{Mic: true, Camera: true}
	guest := func(user string) Account {
		return Account{TenantID: "org", UserID: "guest:" + user, GuestInvite: "invite-digest", Name: user}
	}
	for _, test := range []struct {
		name   string
		status LobbyStatus
	}{
		{"joined", LobbyAdmitted}, {"waiting", LobbyWaiting}, {"allowed", LobbyAdmitted}, {"declined", LobbyDeclined},
	} {
		account := guest(test.name)
		if status, err := s.RequestGuestAdmission(account, r.id, false); err != nil || status != LobbyWaiting {
			t.Fatal(status, err)
		}
		if test.status != LobbyWaiting {
			if err := s.DecideGuestAdmission(host, r.id, r.lobby[account.UserID].ID, test.status); err != nil {
				t.Fatal(err)
			}
		}
	}
	viewer, err := s.Join(guest("joined"), r.id)
	if err != nil || viewer.Slot != -1 {
		t.Fatal(viewer.Slot, err)
	}
	wire := snapshotBytes(t, r)
	for _, secret := range []string{"private-turn-key", "private-http-key", joined.ICEServers[0].Credential} {
		if bytes.Contains(wire, []byte(secret)) {
			t.Fatal("unexpected media credential in snapshot")
		}
	}
	dst := snapshotService(t)
	slices.Reverse(dst.nodes)
	dst.nodes[0].reserved = 9
	dst.nodes[1].used = 7
	recovered, err := dst.decodeClusterRoom(wire, r.tenant, r.id, r.owner)
	if err != nil {
		t.Fatal(err)
	}
	dst.rooms[r.id] = recovered
	if !bytes.Equal(wire, snapshotBytes(t, recovered)) {
		t.Fatal("room changed on restore")
	}
	if recovered.ready != 1 || recovered.slots[0] != recovered.members[joined.Session] || recovered.slots[1] != recovered.byUser[speaker.UserID] ||
		recovered.stage != dst.nodes[1] || dst.nodes[1].reserved != 2 || dst.nodes[1].used != 0 || dst.nodes[0].used != 1 || dst.nodes[0].reserved != 0 ||
		recovered.members[viewer.Session].node != dst.nodes[0] {
		t.Fatal("inconsistent seat, speaker or media mapping")
	}
	s.cancel()
	if recovered.slots[0].ctx.Err() != nil {
		t.Fatal("restored member still depends on previous coordinator")
	}
	dst.joinKey = "host-retry"
	replay, err := dst.Join(host, r.id)
	if err != nil || replay.Session != joined.Session || len(recovered.members) != 3 {
		t.Fatal("lost original join", err)
	}
	waiting := recovered.waitingGuests(time.Now())
	if len(waiting) != 1 || waiting[0].Name != "waiting" {
		t.Fatal(waiting)
	}
	if err := dst.DecideGuestAdmission(host, r.id, waiting[0].ID, LobbyAdmitted); err != nil {
		t.Fatal(err)
	}
	if _, err := dst.Join(guest("declined"), r.id); !errors.Is(err, ErrGuestAdmission) {
		t.Fatal("lost guest denial", err)
	}
	if _, err := dst.Join(guest("allowed"), r.id); err != nil {
		t.Fatal("lost admission", err)
	}
	p := recovered.slots[0]
	dst.reap(time.Now().Add(memberLease+time.Second), false)
	if p.ctx.Err() == nil || recovered.ready != 0 || len(recovered.members) != 0 || dst.nodes[0].used != 0 || dst.nodes[1].reserved != 0 {
		t.Fatal("stale members or reservations after lease expiry")
	}
}

func TestClusterSnapshotEmptyStage(t *testing.T) {
	s := snapshotService(t)
	host := Account{TenantID: "org", UserID: "host"}
	room, err := s.Create(host, CreateOptions{Title: "Test"})
	if err != nil {
		t.Fatal(err)
	}
	r := s.rooms[room.ID]
	for _, bound := range []bool{false, true} {
		if bound {
			if _, err := s.Join(host, r.id); err != nil {
				t.Fatal(err)
			}
			s.detach(r, r.byUser[host.UserID], time.Now())
		}
		dst := snapshotService(t)
		slices.Reverse(dst.nodes)
		result, err := dst.decodeClusterRoom(snapshotBytes(t, r), r.tenant, r.id, r.owner)
		if err != nil || result.reserved || result.stage != nil && !bound || bound && result.stage != dst.nodes[1] || dst.nodes[1].reserved != 0 {
			t.Fatalf("invalid idle binding (bound=%t): %v", bound, err)
		}
		dst.rooms[r.id] = result
		if next, err := dst.Join(host, r.id); err != nil || next.Slot != 0 || result.stage.reserved != Capacity {
			t.Fatal("could not reuse empty room", err)
		}
	}
}

func TestClusterSnapshotRejectsInconsistentState(t *testing.T) {
	s := snapshotService(t)
	host := Account{TenantID: "org", UserID: "host"}
	room, err := s.Create(host, CreateOptions{Title: "Test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []Account{host, {TenantID: "org", UserID: "peer"}} {
		if _, err := s.Join(a, room.ID); err != nil {
			t.Fatal(err)
		}
	}
	r := s.rooms[room.ID]
	data := snapshotBytes(t, r)
	dst := snapshotService(t)
	dst.nodes[0].used = 3
	check := func(t *testing.T, wire []byte) {
		t.Helper()
		if got, err := dst.decodeClusterRoom(wire, r.tenant, r.id, r.owner); err == nil || got != nil || dst.nodes[0].used != 3 || dst.nodes[0].reserved != 0 {
			t.Fatalf("accepted invalid state or changed counters: %v", err)
		}
	}
	check(t, data[:len(data)-1])
	check(t, append(slices.Clone(data), []byte("{}")...))
	for label, mutate := range map[string]func(*clusterRoomSnapshot){
		"version":        func(s *clusterRoomSnapshot) { s.Version++ },
		"tenant":         func(s *clusterRoomSnapshot) { s.Tenant = "foreign" },
		"room":           func(s *clusterRoomSnapshot) { s.ID = "other" },
		"owner":          func(s *clusterRoomSnapshot) { s.Owner = "peer" },
		"missing stage":  func(s *clusterRoomSnapshot) { s.Stage = "" },
		"missing node":   func(s *clusterRoomSnapshot) { s.Members[0].Origin = "https://unknown.test" },
		"wrong stage":    func(s *clusterRoomSnapshot) { s.Members[0].Origin = "https://edge.test" },
		"session":        func(s *clusterRoomSnapshot) { s.Members[0].ID = s.Members[1].ID },
		"user":           func(s *clusterRoomSnapshot) { s.Members[0].User = s.Members[1].User },
		"missing slot":   func(s *clusterRoomSnapshot) { s.Members[0].Slot = nil },
		"shared slot":    func(s *clusterRoomSnapshot) { s.Members[0].Slot = s.Members[1].Slot },
		"oversized slot": func(s *clusterRoomSnapshot) { *s.Members[0].Slot = Capacity },
		"negative slot":  func(s *clusterRoomSnapshot) { *s.Members[0].Slot = -1 },
	} {
		t.Run(label, func(t *testing.T) {
			var snap clusterRoomSnapshot
			if err := json.Unmarshal(data, &snap); err != nil {
				t.Fatal(err)
			}
			mutate(&snap)
			wire, err := json.Marshal(snap)
			if err != nil {
				t.Fatal(err)
			}
			check(t, wire)
		})
	}
}
