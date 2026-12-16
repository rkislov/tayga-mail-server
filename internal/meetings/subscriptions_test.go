// SPDX-License-Identifier: Apache-2.0
package meetings

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/meetingmedia"
)

func TestLargeRoomAdmissionAndSnapshot(t *testing.T) {
	cfg := config.MeetingsConfig{RoomCapacity: 500, MediaTokenEnv: "TEST_MEETINGS_500_TOKEN", Nodes: []config.MeetingNodeConfig{{URL: "https://test.invalid", Capacity: 500}}}
	t.Setenv(cfg.MediaTokenEnv, strings.Repeat("X", 32))
	s, err := Start(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	owner := Account{TenantID: "org", UserID: "host"}
	room, err := s.Create(owner, CreateOptions{Title: "500"})
	if err != nil || room.StageSize != 500 {
		t.Fatal(room, err)
	}
	for i := range meetingmedia.MaxStageSize {
		user := Account{TenantID: "org", UserID: fmt.Sprint(i)}
		j, e := s.Join(user, room.ID)
		if e != nil || j.Slot != i {
			t.Fatalf("slot %d: %+v %v", i, j, e)
		}
	}
	if _, err = s.Join(owner, room.ID); !errors.Is(err, ErrFull) {
		t.Fatalf("501st join: %v", err)
	}
	s.mu.Lock()
	data, err := encodeClusterRoom(s.rooms[room.ID])
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	restored, err := s.isolated(t.Context()).decodeClusterRoom(data, "org", room.ID, owner.UserID)
	if err != nil || len(restored.members) != 500 || restored.slots[499].user != "499" {
		t.Fatalf("last participant: %v", err)
	}
	cfg.Nodes[0].Capacity = 499
	if err := cfg.Validate(); err == nil {
		t.Error("allowed stage larger than any node")
	}
	cfg.Nodes[0].Capacity = 1000
	cfg.RoomCapacity = 501
	if err := cfg.Validate(); err == nil {
		t.Error("allowed more than 500")
	}
}

func TestSubscriptionWire(t *testing.T) {
	for _, raw := range []string{`{"subscriptions":null}`, `{"subscriptions":[null]}`, `{"subscriptions":[` + strings.Repeat("1,", meetingmedia.MaxVideoWindows) + `2]}`} {
		var r StateRequest
		if json.Unmarshal([]byte(raw), &r) == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, raw := range []string{`{}`, `{"subscriptions":[]}`, `{"subscriptions":[0,499]}`} {
		var req StateRequest
		if err := json.Unmarshal([]byte(raw), &req); err != nil {
			t.Fatal(err)
		}
		wire, e := json.Marshal(req)
		if e != nil {
			t.Fatal(e)
		}
		var roundtrip StateRequest
		if e = json.Unmarshal(wire, &roundtrip); e != nil || (roundtrip.Subscriptions == nil) != (raw == "{}") {
			t.Fatalf("omitted vs clear: %s %v", wire, e)
		}
	}
}
