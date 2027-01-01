package meetings

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
)

func TestRoomCapacityAndLease(t *testing.T) {
	s := testService(t)
	owner := Account{TenantID: "tenant", UserID: "owner"}
	room, err := s.Create(owner, CreateOptions{Title: "  Test room  "})
	if err != nil || room.Title != "Test room" || room.Capacity != 20 || room.StageSize != 20 {
		t.Fatalf("create room: %+v %v", room, err)
	}
	if _, err := s.Room(Account{TenantID: "other", UserID: owner.UserID}, room.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign tenant accessed meeting: %v", err)
	}
	type result struct {
		account Account
		joined  Join
		err     error
	}
	var workers sync.WaitGroup
	results := make(chan result, Capacity+1)
	for id := range Capacity + 1 {
		workers.Go(func() {
			account := Account{TenantID: owner.TenantID, UserID: fmt.Sprint(id)}
			joined, err := s.Join(account, room.ID)
			results <- result{account, joined, err}
		})
	}
	workers.Wait()
	close(results)
	slots := map[int]result{}
	var waiting Account
	for r := range results {
		if errors.Is(r.err, ErrFull) {
			waiting = r.account
			continue
		}
		if r.err != nil || r.joined.Slot < 0 || r.joined.Slot >= Capacity || slots[r.joined.Slot].joined.Session != "" {
			t.Fatalf("unexpected join result: %+v", r)
		}
		slots[r.joined.Slot] = r
	}
	if len(slots) != Capacity || waiting.UserID == "" {
		t.Fatalf("expected %d slots and one rejected join: %+v %+v", Capacity, slots, waiting)
	}
	first := slots[0]
	if _, err := s.Join(first.account, room.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("account joined twice: %v", err)
	}
	if err := s.Leave(waiting, room.ID, first.joined.Session); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another user removed a member: %v", err)
	}
	if err := s.Leave(first.account, room.ID, first.joined.Session); err != nil {
		t.Fatal(err)
	}
	if joined, err := s.Join(waiting, room.ID); err != nil || joined.Slot != 0 {
		t.Fatalf("left slot was not reused: %+v %v", joined, err)
	}
	s.reap(time.Now().Add(memberLease+time.Second), false)
	if _, err := s.Join(owner, room.ID); err != nil {
		t.Fatalf("expired members held their places: %v", err)
	}
	s.reap(room.Expires, false)
	if _, err := s.Room(owner, room.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired room remained accessible: %v", err)
	}
}

func testService(t *testing.T) *Service {
	t.Helper()
	t.Setenv("TAYGA_MEETINGS_TEST_TOKEN", "test-token-with-at-least-thirty-two-characters")
	s, err := Start(t.Context(), config.MeetingsConfig{MediaTokenEnv: "TAYGA_MEETINGS_TEST_TOKEN", Nodes: []config.MeetingNodeConfig{
		{URL: "https://stage.test", Capacity: 350}, {URL: "https://edge-a.test", Capacity: 350}, {URL: "https://edge-b.test", Capacity: 350},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestEmptyRoomsReleaseMeetingSlot(t *testing.T) {
	s := testService(t)
	account := Account{TenantID: "tenant", UserID: "host"}
	input := CreateOptions{Title: "Meeting"}
	room, err := s.Create(account, input)
	if err != nil {
		t.Fatal(err)
	}
	joined, err := s.Join(account, room.ID)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	runtime := s.rooms[room.ID]
	created := runtime.emptySince
	runtime.members[joined.Session].expires = created.Add(roomIdle + time.Minute)
	s.mu.Unlock()
	s.reap(created.Add(roomIdle), false)
	if _, err := s.Room(account, room.ID); err != nil {
		t.Fatalf("active room expired: %v", err)
	}
	s.reap(created.Add(roomIdle+time.Minute), false)
	s.mu.Lock()
	stale := runtime.emptySince
	s.mu.Unlock()
	s.reap(stale.Add(roomIdle-time.Second), false)
	if _, err := s.Room(account, room.ID); err != nil {
		t.Fatalf("empty-room grace period ended early: %v", err)
	}
	s.reap(stale.Add(roomIdle), false)
	if _, err := s.Room(account, room.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty room survived its idle timeout: %v", err)
	}
	if _, err := s.EnsureRoom(account, room.ID, input); err != nil {
		t.Fatalf("an existing meeting link cannot reopen the room: %v", err)
	}
}

func TestWebinarPlacementAtRoomLimit(t *testing.T) {
	s := testService(t)
	owner := Account{TenantID: "same", UserID: "owner", Email: "owner@example.test"}
	room, err := s.Create(owner, CreateOptions{Title: "Webinar", Webinar: true, Speakers: []string{"speaker@example.test"}})
	if err != nil || room.Capacity != 1000 || room.StageSize != 6 {
		t.Fatalf("webinar: %+v %v", room, err)
	}
	other := Account{TenantID: "same", UserID: "speaker", Email: "speaker@example.test"}
	host, err := s.Join(owner, room.ID)
	if err != nil || host.Slot != 0 {
		t.Fatalf("host: %+v %v", host, err)
	}
	speaker, err := s.Join(other, room.ID)
	if err != nil || speaker.Slot != 1 {
		t.Fatalf("presenter: %+v %v", speaker, err)
	}
	for id := range 998 {
		viewer := Account{TenantID: "same", UserID: fmt.Sprint(id)}
		joined, err := s.Join(viewer, room.ID)
		if err != nil || joined.Slot != -1 {
			t.Fatalf("viewer %d: %+v %v", id, joined, err)
		}
	}
	if _, err := s.Join(Account{TenantID: "same", UserID: "overflow"}, room.ID); !errors.Is(err, ErrFull) {
		t.Fatalf("overflow should be rejected: %v", err)
	}
	for _, node := range s.nodes {
		if node.used < 300 || node.used+node.reserved > node.capacity {
			t.Fatalf("unbalanced worker: %+v", node)
		}
	}
}

func TestPlacesThousandParticipantsAcrossRooms(t *testing.T) {
	s := testService(t)
	for id := 0; id < 1000; {
		account := Account{TenantID: "same", UserID: fmt.Sprint(id)}
		room, err := s.Create(account, CreateOptions{Title: "Meeting"})
		if err != nil {
			t.Fatal(err)
		}
		for slot := 0; slot < Capacity && id < 1000; slot++ {
			account.UserID = fmt.Sprint(id)
			joined, err := s.Join(account, room.ID)
			if err != nil || joined.Slot != slot {
				t.Fatalf("room %s contains %+v, %v", room.ID, joined, err)
			}
			id++
		}
	}
	for _, node := range s.nodes {
		if node.reserved < 300 || node.reserved > node.capacity {
			t.Fatalf("unbalanced room placement: %+v", node)
		}
	}
}

func TestRunningMeetingRenewsBeyondOriginalDeadline(t *testing.T) {
	s, _ := recoveryService(t, 20)
	a, r, j := recoveryRoom(t, s)
	s.mu.Lock()
	r.started = time.Now().Add(-25 * time.Hour)
	r.expires = time.Now().Add(10 * time.Second)
	deadline := r.expires
	s.mu.Unlock()
	report, err := s.Sync(t.Context(), a, r.id, j.Session, StateRequest{})
	if err != nil || report.Room.ElapsedSeconds < 25*3600 || report.Room.Expires.Before(deadline.Add(time.Hour)) {
		t.Fatalf("active call not renewed: %+v, %v", report.Room, err)
	}
	s.mu.Lock()
	snapshot, encodeErr := encodeClusterRoom(r)
	s.mu.Unlock()
	if encodeErr != nil {
		t.Fatal(encodeErr)
	}
	restored, err := s.decodeClusterRoom(snapshot, a.TenantID, r.id, a.UserID)
	if err != nil || restored.view().ElapsedSeconds < 25*3600 {
		t.Fatal("timer lost across restore", err)
	}
	s.reap(deadline, false)
	if _, err := s.Room(a, r.id); err != nil {
		t.Fatal(err)
	}
	if err := s.Leave(a, r.id, j.Session); err != nil {
		t.Fatal(err)
	}
	if room, err := s.Room(a, r.id); err != nil || room.ElapsedSeconds != 0 {
		t.Fatal("elapsed time not reset")
	}
	s.reap(time.Now().Add(roomIdle+time.Second), false)
	if _, err := s.Room(a, r.id); !errors.Is(err, ErrNotFound) {
		t.Fatal("unused room survived")
	}
}

func TestMeetingEffectsBelongToOrganizerAndCurrentCall(t *testing.T) {
	s, _ := recoveryService(t, 20)
	host, r, j := recoveryRoom(t, s)
	other := Account{TenantID: host.TenantID, UserID: "other"}
	peer := recoveryJoin(t, s, other, r.id)
	if _, err := s.Sync(t.Context(), other, r.id, peer.Session, StateRequest{Effect: "summer"}); !errors.Is(err, ErrInvalid) {
		t.Fatal("participant changed effect", err)
	}
	if _, err := s.Sync(t.Context(), host, r.id, j.Session, StateRequest{Effect: "external"}); !errors.Is(err, ErrInvalid) {
		t.Fatal("unsupported effect", err)
	}
	for _, effect := range []string{"winter", "spring", "summer", "autumn", "off", "autumn"} {
		state, err := s.Sync(t.Context(), host, r.id, j.Session, StateRequest{Effect: effect})
		if err != nil || !state.CanManageEffects || state.Room.Effect != effect {
			t.Fatal("organizer effect", effect, err)
		}
		state, err = s.Sync(t.Context(), other, r.id, peer.Session, StateRequest{})
		if err != nil || state.CanManageEffects || state.Room.Effect != effect {
			t.Fatal("participant effect", effect, err)
		}
	}
	restored, err := s.decodeClusterRoom(snapshotBytes(t, r), r.tenant, r.id, r.owner)
	if err != nil || restored.effect != "autumn" {
		t.Fatal("lost room effect", err)
	}
	if err := s.Leave(host, r.id, j.Session); err != nil {
		t.Fatal(err)
	}
	if r.effect != "autumn" {
		t.Fatal("lost effect while participant was present")
	}
	if err := s.Leave(other, r.id, peer.Session); err != nil {
		t.Fatal(err)
	}
	if r.effect != "" {
		t.Fatal("effect carried over to a new call")
	}
}
