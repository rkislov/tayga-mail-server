// SPDX-License-Identifier: Apache-2.0
package meetings

import (
	"bytes"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
)

func TestClusterShards500(t *testing.T) {
	db := capacityDB(t)
	s := capacityService(t, 250, "https://a.test", "https://b.test", "https://c.test")
	s.roomCapacity, s.nodesPerRoom = 500, 2
	ctx := t.Context()
	owner := Account{TenantID: "t", UserID: "host"}
	room, err := s.Create(owner, CreateOptions{Title: "Distributed"})
	if err != nil {
		t.Fatal(err)
	}
	r := s.rooms[room.ID]
	for i := range 500 {
		user := owner
		if i != 0 {
			user.UserID = fmt.Sprint("user", i)
		}
		j, err := s.Join(user, r.id)
		if err != nil {
			t.Fatalf("join %d: %v", i, err)
		}
		p := r.members[j.Session]
		if p.slot != i || p.node != s.nodes[i%2] {
			t.Fatalf("bad assignment at %d", i)
		}
		p.ready = true
		r.ready++
	}
	if _, err = s.Join(Account{TenantID: "t", UserID: "overflow"}, r.id); !errors.Is(err, ErrFull) {
		t.Fatal("overflow", err)
	}
	wire := snapshotBytes(t, r)
	restored, err := s.isolated(ctx).decodeClusterRoom(wire, r.tenant, r.id, r.owner)
	if err != nil || !bytes.Equal(wire, snapshotBytes(t, restored)) {
		t.Fatal("restore", err)
	}
	bad := bytes.ReplaceAll(wire, []byte("https://b.test"), []byte("https://a.test"))
	if _, err = s.isolated(ctx).decodeClusterRoom(bad, r.tenant, r.id, r.owner); err == nil {
		t.Fatal("duplicate shard accepted")
	}
	save := func(limit int) error { return capacitySave(ctx, db, s, r.tenant, r.id, false, limit) }
	if err = save(499); !errors.Is(err, ErrLimit) {
		t.Fatal("tenant limit", err)
	}
	assertCapacity(t, db, 0, 0)
	if err = save(500); err != nil {
		t.Fatal(err)
	}
	assertCapacity(t, db, 2, 500)
	if err = s.relocate(ctx, r, r.shards[0], map[*mediaNode]int{s.nodes[2]: 250}); err != nil {
		t.Fatal(err)
	}
	if r.ready != 250 || len(r.shards) != 2 || r.shards[0] != s.nodes[2] || r.shards[1] != s.nodes[1] {
		t.Fatal("migration changed surviving shard")
	}
	for id, p := range r.members {
		if p.reconnect != (p.slot%2 == 0) || p.node != r.nodeForSlot(p.slot) || restored.members[id].slot != p.slot {
			t.Fatal("invalid binding", p.slot)
		}
	}
	if _, err = s.isolated(ctx).decodeClusterRoom(snapshotBytes(t, r), r.tenant, r.id, r.owner); err != nil {
		t.Fatal(err)
	}
	if err = save(500); err != nil {
		t.Fatal("tenant charged twice after relocation", err)
	}
	assertCapacity(t, db, 3, 750)
	t.Log("500 seats, 250+250, persistent restore, 250 re-offers, 250 unaffected, grace lease excluded from tenant quota")
	for _, p := range r.members {
		s.detach(r, p, time.Now())
	}
	for _, n := range s.nodes {
		if n.reserved != 0 {
			t.Fatal("leaked reservation", n.reserved)
		}
	}
}

func TestClusterShardsAdmission(t *testing.T) {
	c := config.MeetingsConfig{RoomCapacity: 21, NodesPerRoom: 2, MediaTokenEnv: "MEDIA", Nodes: []config.MeetingNodeConfig{{URL: "https://a.test", Capacity: 10}, {URL: "https://b.test", Capacity: 10}}}
	if c.Validate() == nil {
		t.Fatal("accepted insufficient aggregate capacity")
	}
	c.Nodes[1].Capacity++
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	s := capacityService(t, 10, "https://a.test", "https://b.test")
	s.nodes[1].capacity = 11
	s.nodesPerRoom = 2
	r := &meetingRoom{mediaSlots: 21}
	s.nodes[0].unavailableUntil = time.Now().Add(time.Minute)
	if err := s.reserveShards(r); !errors.Is(err, ErrLimit) || r.shards != nil || s.nodes[1].reserved != 0 {
		t.Fatal("partial admission", err)
	}
	s.nodes[0].unavailableUntil = time.Time{}
	if err := s.reserveShards(r); err != nil || s.nodes[1].reserved != 11 || s.nodes[0].reserved != 10 || r.nodeForSlot(20) != s.nodes[1] {
		t.Fatal("unbalanced", err)
	}
}
