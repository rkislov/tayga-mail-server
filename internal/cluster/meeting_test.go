package cluster

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

func coordinator(t *testing.T, d *Directory, id string, capacity int) Node {
	t.Helper()
	n := register(t, d, id, 1)
	if err := d.RegisterCoordinator(t.Context(), n, "site-"+id, capacity); err != nil {
		t.Fatal(err)
	}
	return n
}

func meetingTarget() MeetingTarget {
	return MeetingTarget{TenantID: "org", RoomID: uuid.NewString(), OwnerID: uuid.NewString(), Create: true}
}

func TestMeetingPoolSeparateFromAccounts(t *testing.T) {
	ctx := t.Context()
	d := testDirectory(t)
	regular := register(t, d, "regular", 1000)
	m := meetingTarget()
	if _, err := d.ResolveMeeting(ctx, m); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("regular backend was eligible: %v", err)
	}
	if _, err := d.Resolve(ctx, m.Key()); err == nil {
		t.Fatal("mail resolver accepted a meeting")
	}
	workspace, err := d.Resolve(ctx, "service:workspace")
	if err != nil || workspace.NodeID != regular.ID {
		t.Fatalf("workspace=%v %v", workspace, err)
	}
	a := coordinator(t, d, "a", 2)
	b := coordinator(t, d, "b", 4)
	if err := d.RegisterCoordinator(ctx, b, "site-b", 4); err != nil {
		t.Fatal(err)
	}
	if err := d.RegisterCoordinator(ctx, b, "site-b", 5); !errors.Is(err, ErrConflict) {
		t.Fatalf("capacity changed: %v", err)
	}
	m.Site = "site-b"
	first, err := d.ResolveMeeting(ctx, m)
	if err != nil || first.NodeID != b.ID {
		t.Fatalf("site not preferred: %v %v", first, err)
	}
	m.Site = "site-a"
	if r, err := d.ResolveMeeting(ctx, m); err != nil || r != first {
		t.Fatalf("frontend changed assignment: %v %v", r, err)
	}
	if err := d.Check(ctx, first); !errors.Is(err, ErrStale) {
		t.Fatalf("ordinary route accepted: %v", err)
	}
	foreign := m
	foreign.TenantID = "other"
	if err := d.CheckMeeting(ctx, foreign, first); !errors.Is(err, ErrStale) {
		t.Fatalf("foreign route accepted: %v", err)
	}
	if r, err := d.ResolveMeeting(ctx, foreign); err != nil || r.NodeID != a.ID || r.Account == first.Account {
		t.Fatalf("other tenant conflated: %v %v", r, err)
	}
	for range 4 {
		if _, err := d.ResolveMeeting(ctx, meetingTarget()); err != nil {
			t.Fatal(err)
		}
	}
	nodes, err := d.Coordinators(ctx)
	if err != nil || len(nodes) != 2 || nodes[0].Rooms != 2 || nodes[1].Rooms != 4 {
		t.Fatalf("weighted placement=%+v %v", nodes, err)
	}
	if _, err := d.ResolveMeeting(ctx, meetingTarget()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("overbooking: %v", err)
	}
	accounts, err := d.Inspect(ctx, workspace.Account)
	if err != nil || accounts.TotalAssignments != 1 || accounts.Assignment == nil || accounts.Assignment.Route != workspace {
		t.Fatalf("account assignments changed: %+v %v", accounts, err)
	}
}

func TestMeetingRecoveryRequiresFenceAndNewGeneration(t *testing.T) {
	ctx := t.Context()
	d := testDirectory(t)
	a := coordinator(t, d, "a", 10)
	m := meetingTarget()
	old, err := d.ResolveMeeting(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	b := coordinator(t, d, "b", 10)
	if err = d.Drain(ctx, a.ID, a.Incarnation); err != nil {
		t.Fatal(err)
	}
	if r, err := d.ResolveMeeting(ctx, m); err != nil || r != old {
		t.Fatalf("drain moved a room: %v %v", r, err)
	}
	if r, err := d.ResolveMeeting(ctx, meetingTarget()); err != nil || r.NodeID != b.ID {
		t.Fatalf("draining coordinator received a new room: %v %v", r, err)
	}
	expire(t, d, a)
	if _, err = d.ResolveMeeting(ctx, m); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("transferred on heartbeat expiry: %v", err)
	}
	if err = d.CheckMeeting(ctx, m, old); err == nil {
		t.Fatal("unhealthy owner accepted")
	}
	if err = d.Fence(ctx, a.ID, a.Incarnation, "test fixture isolated"); err != nil {
		t.Fatal(err)
	}
	reboot := register(t, d, a.ID, 1)
	if err = d.RegisterCoordinator(ctx, a, "site-a", 10); !errors.Is(err, ErrStale) {
		t.Fatalf("old boot returned: %v", err)
	}
	if count, err := d.ReassignFenced(ctx, 100); err != nil || count.Transferred != 0 {
		t.Fatalf("ordinary recovery touched room: %+v %v", count, err)
	}
	m.Create = false
	if _, err = d.ResolveMeeting(ctx, m); !errors.Is(err, ErrStale) {
		t.Fatalf("old participant traffic acquired room: %v", err)
	}
	m.Create = true
	second, err := d.ResolveMeeting(ctx, m)
	if err != nil || second.Generation != old.Generation+1 || second.NodeID != b.ID {
		t.Fatalf("old capabilities inherited: %v %v", second, err)
	}
	if err := d.CheckMeeting(ctx, m, old); !errors.Is(err, ErrStale) {
		t.Fatalf("old generation accepted: %v", err)
	}
	if err = d.RegisterCoordinator(ctx, reboot, "site-a", 10); err != nil {
		t.Fatal(err)
	}
	if err = d.CheckMeeting(ctx, m, second); err != nil {
		t.Fatal(err)
	}
}

func TestMeetingConcurrentLastRoomAndOrganizerLimit(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		nodes, capacity, want int
		denied                error
	}{
		{"last room", 1, 1, 1, ErrUnavailable},
		{"one organizer across nodes", 2, 12, 4, ErrMeetingLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			d := testDirectory(t)
			for i := range tc.nodes {
				coordinator(t, d, fmt.Sprint("c", i), tc.capacity)
			}
			var group sync.WaitGroup
			var wins atomic.Int32
			for range 16 {
				group.Go(func() {
					m := meetingTarget()
					m.OwnerID = "same-user"
					if _, err := d.ResolveMeeting(ctx, m); err == nil {
						wins.Add(1)
					} else if !errors.Is(err, tc.denied) {
						t.Errorf("unexpected result: %v", err)
					}
				})
			}
			group.Wait()
			if int(wins.Load()) != tc.want {
				t.Fatalf("got %d successful assignments, want %d", wins.Load(), tc.want)
			}
		})
	}
}

func TestMeetingReleaseWhileInFlightAndReopen(t *testing.T) {
	ctx := t.Context()
	d := testDirectory(t)
	n := coordinator(t, d, "a", 1)
	m := meetingTarget()
	r, err := d.ResolveMeeting(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	b := HTTPBackend{Node: n, Directory: d, Meeting: func(*http.Request) (MeetingTarget, bool, error) { return m, true, nil }}
	sweep := func(present bool) {
		t.Helper()
		if err := b.ReleaseIdleMeetings(ctx, func(string, string) bool { return present }); err != nil {
			t.Fatal(err)
		}
	}
	sweep(false)
	if err = d.CheckMeeting(ctx, m, r); err != nil {
		t.Fatalf("new assignment released: %v", err)
	}
	if _, err = d.DB.Exec(`UPDATE dynamic_cluster_meetings SET assigned_at=clock_timestamp()-interval '10 minutes'`); err != nil {
		t.Fatal(err)
	}
	sweep(true)
	if !b.inFlight.start(m.Key()) {
		t.Fatal("cannot start request")
	}
	sweep(false)
	if err = d.CheckMeeting(ctx, m, r); err != nil {
		t.Fatal(err)
	}
	b.inFlight.finish(m.Key())
	expire(t, d, n)
	sweep(false)
	if _, err := d.ResolveMeeting(ctx, m); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unhealthy collector released a room: %v", err)
	}
	if err := d.Heartbeat(ctx, n.ID, n.Incarnation); err != nil {
		t.Fatal(err)
	}
	sweep(false)
	if err = d.CheckMeeting(ctx, m, r); !errors.Is(err, ErrStale) {
		t.Fatalf("idle route still valid: %v", err)
	}
	next, err := d.ResolveMeeting(ctx, m)
	if err != nil || next.Generation != r.Generation+1 {
		t.Fatalf("reopened stale generation: %v %v", next, err)
	}
	if err = d.CheckMeeting(ctx, m, r); !errors.Is(err, ErrStale) {
		t.Fatalf("stale route revived: %v", err)
	}
}

func TestMeetingKeysMustComeFromAuthorizedResolver(t *testing.T) {
	m := meetingTarget()
	req := httptest.NewRequest(http.MethodGet, "/dummy", nil)
	fallback := func(*http.Request) (string, error) { return m.Key(), nil }
	if _, _, err := resolveTarget(req, fallback, nil); err == nil {
		t.Fatal("unverified account resolver supplied room key")
	}
	for _, bad := range []string{"", "tenant:room", "\norg"} {
		invalid := m
		invalid.TenantID = bad
		if invalid.valid() {
			t.Errorf("accepted invalid tenant %q", bad)
		}
	}
	if _, _, err := resolveTarget(req, func(*http.Request) (string, error) { t.Fatal("unexpected fallback"); return "", nil }, func(*http.Request) (MeetingTarget, bool, error) { return m, false, ErrMeetingNotFound }); !errors.Is(err, ErrMeetingNotFound) {
		t.Fatalf("bad route: %v", err)
	}
}

// Exercise only the assignment directory. The distinct HTTP pilot checks
// actual room joins, while this test simulates loss of two node incarnations.
func TestMeetingDirectory500RoomsAfterSiteFence(t *testing.T) {
	ctx := t.Context()
	d := testDirectory(t)
	var failed []Node
	for _, site := range []string{"east", "west"} {
		for i := range 2 {
			n := register(t, d, fmt.Sprintf("%s-%d", site, i), 1)
			if err := d.RegisterCoordinator(ctx, n, site, 300); err != nil {
				t.Fatal(err)
			}
			if site == "east" {
				failed = append(failed, n)
			}
		}
	}
	type assignment struct {
		target MeetingTarget
		route  Route
	}
	active := make([]assignment, 500)
	for i := range active {
		m := meetingTarget()
		m.OwnerID = fmt.Sprintf("organizer-%d", i/4)
		r, err := d.ResolveMeeting(ctx, m)
		if err != nil {
			t.Fatal(err)
		}
		active[i] = assignment{m, r}
	}
	nodes, err := d.Coordinators(ctx)
	if err != nil || len(nodes) != 4 {
		t.Fatalf("missing coordinators %v %v", nodes, err)
	}
	for _, c := range nodes {
		if c.Rooms != 125 {
			t.Fatalf("uneven initial distribution: %+v", nodes)
		}
	}
	for _, n := range failed {
		expire(t, d, n)
	}
	var blocked int
	for _, a := range active {
		if a.route.NodeID != failed[0].ID && a.route.NodeID != failed[1].ID {
			continue
		}
		if _, err := d.ResolveMeeting(ctx, a.target); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("moved before fencing: %v", err)
		}
		blocked++
	}
	for _, n := range failed {
		if err := d.Fence(ctx, n.ID, n.Incarnation, "simulation: east site offline"); err != nil {
			t.Fatal(err)
		}
	}
	var changed int
	for _, a := range active {
		r, err := d.ResolveMeeting(ctx, a.target)
		if err != nil {
			t.Fatal(err)
		}
		if a.route.NodeID == failed[0].ID || a.route.NodeID == failed[1].ID {
			if r.Generation != a.route.Generation+1 || r.NodeID == a.route.NodeID || !errors.Is(d.CheckMeeting(ctx, a.target, a.route), ErrStale) {
				t.Fatalf("unsafe transfer %v -> %v", a.route, r)
			}
			changed++
		} else if r != a.route {
			t.Fatalf("moved healthy room %v -> %v", a.route, r)
		}
	}
	if blocked != 250 || changed != 250 {
		t.Fatalf("blocked %d, transferred %d", blocked, changed)
	}
	nodes, err = d.Coordinators(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range nodes {
		if c.Site == "east" && (c.Live || c.Rooms != 0) || c.Site == "west" && (!c.Live || c.Rooms != 250) {
			t.Fatalf("unexpected final assignment: %+v", nodes)
		}
	}
	t.Log("4 x 125 assigned, 250 blocked before fence, 250 new generations, 250 unchanged, 2 x 250 assigned")
	// Allow 12 more rooms in this tenant, despite a physical capacity of 600.
	for range 12 {
		if _, err := d.ResolveMeeting(ctx, meetingTarget()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.ResolveMeeting(ctx, meetingTarget()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("tenant cap exceeded: %v", err)
	}
	additional := meetingTarget()
	additional.TenantID = "second"
	if _, err := d.ResolveMeeting(ctx, additional); err != nil {
		t.Fatalf("other tenant lost available capacity: %v", err)
	}
}
