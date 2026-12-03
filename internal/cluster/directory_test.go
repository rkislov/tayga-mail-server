package cluster

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
)

func testDirectory(t *testing.T) *Directory {
	t.Helper()
	dsn := os.Getenv("TAYGA_TEST_CLUSTER_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set TAYGA_TEST_CLUSTER_POSTGRES_DSN to run PostgreSQL cluster integration tests")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		t.Fatal("test DSN must be a PostgreSQL URL")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := "cluster_test_" + uuid.NewString()[:8]
	if _, err = admin.Exec(`CREATE SCHEMA ` + schema); err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close(); admin.Exec(`DROP SCHEMA ` + schema + ` CASCADE`); admin.Close() })
	d := &Directory{DB: db, Timeout: time.Minute}
	if err = d.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return d
}

func register(t *testing.T, d *Directory, id string, capacity int) Node {
	t.Helper()
	n := Node{ID: id, Incarnation: uuid.NewString(), URL: "https://" + id + ":8443", Capacity: capacity}
	if err := d.Register(context.Background(), n); err != nil {
		t.Fatal(err)
	}
	return n
}

func expire(t *testing.T, d *Directory, n Node) {
	t.Helper()
	if _, err := d.DB.Exec(`UPDATE dynamic_cluster_nodes SET heartbeat=clock_timestamp()-interval '2 minutes' WHERE node_id=$1`, n.ID); err != nil {
		t.Fatal(err)
	}
}

func TestDynamicAssignmentsRemainStickyAndBalance(t *testing.T) {
	d := testDirectory(t)
	ctx := context.Background()
	register(t, d, "a", 1)
	register(t, d, "b", 2)
	for i := 0; i < 90; i++ {
		if _, err := d.Resolve(ctx, fmt.Sprint("user-", i)); err != nil {
			t.Fatal(err)
		}
	}
	nodes, err := d.Nodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if nodes[0].Accounts != 30 || nodes[1].Accounts != 60 {
		t.Fatalf("weighted distribution: %+v", nodes)
	}
	r, err := d.Resolve(ctx, "user-0")
	if err != nil {
		t.Fatal(err)
	}
	register(t, d, "c", 100)
	r2, err := d.Resolve(ctx, "user-0")
	if err != nil {
		t.Fatal(err)
	}
	if r != r2 {
		t.Fatalf("adding a backend moved an existing account: %+v -> %+v", r, r2)
	}
}

func TestStartingNodeCannotReceiveAccountsOrReactivateAfterFence(t *testing.T) {
	d := testDirectory(t)
	ctx := context.Background()
	n := Node{ID: "starting", Incarnation: uuid.NewString(), URL: "https://starting:8443", Capacity: 1, State: "starting"}
	if err := d.Register(ctx, n); err != nil {
		t.Fatal(err)
	}
	if err := d.Heartbeat(ctx, n.ID, n.Incarnation); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Resolve(ctx, "mail:user"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("starting node received account: %v", err)
	}
	if err := d.Activate(ctx, n.ID, n.Incarnation); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Resolve(ctx, "mail:user"); err != nil {
		t.Fatal(err)
	}
	if err := d.Fence(ctx, n.ID, n.Incarnation, "test VM powered off"); err != nil {
		t.Fatal(err)
	}
	if err := d.Activate(ctx, n.ID, n.Incarnation); !errors.Is(err, ErrStale) {
		t.Fatalf("fenced node activated: %v", err)
	}
}

func TestConcurrentResolversAgree(t *testing.T) {
	d := testDirectory(t)
	ctx := context.Background()
	register(t, d, "a", 1)
	register(t, d, "b", 1)
	const count = 32
	routes := make(chan Route, count)
	errs := make(chan error, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); r, err := d.Resolve(ctx, "one-account"); routes <- r; errs <- err }()
	}
	wg.Wait()
	close(routes)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var first Route
	for r := range routes {
		if first.Account == "" {
			first = r
		}
		if r != first {
			t.Fatalf("conflicting owners: %+v / %+v", first, r)
		}
	}
	if first.Generation != 1 {
		t.Fatalf("generation: %d", first.Generation)
	}
}

func TestTimeoutRequiresFencingAndRejectsOldGeneration(t *testing.T) {
	d := testDirectory(t)
	ctx := context.Background()
	a := register(t, d, "a", 1)
	r, err := d.Resolve(ctx, "user")
	if err != nil {
		t.Fatal(err)
	}
	register(t, d, "b", 1)
	expire(t, d, a)
	if _, err = d.Resolve(ctx, "user"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("heartbeat expiry must not transfer ownership: %v", err)
	}
	if err = d.Check(ctx, r); !errors.Is(err, ErrStale) {
		t.Fatalf("expired owner check: %v", err)
	}
	if err = d.Fence(ctx, a.ID, a.Incarnation, ""); err == nil {
		t.Fatal("missing evidence accepted")
	}
	if err = d.Fence(ctx, a.ID, a.Incarnation, "hypervisor confirmed powered off"); err != nil {
		t.Fatal(err)
	}
	r2, err := d.Resolve(ctx, "user")
	if err != nil {
		t.Fatal(err)
	}
	if r2.NodeID != "b" || r2.Generation != 2 {
		t.Fatalf("route after fencing: %+v", r2)
	}
	if err = d.Check(ctx, r); !errors.Is(err, ErrStale) {
		t.Fatalf("old route accepted: %v", err)
	}
	if err = d.Heartbeat(ctx, a.ID, a.Incarnation); !errors.Is(err, ErrStale) {
		t.Fatalf("fenced node resurrected: %v", err)
	}
}

func TestDrainKeepsExistingAccountsAndDoesNotReviveOnRegister(t *testing.T) {
	d := testDirectory(t)
	ctx := context.Background()
	a := register(t, d, "a", 1)
	r, err := d.Resolve(ctx, "old")
	if err != nil {
		t.Fatal(err)
	}
	if err = d.Drain(ctx, a.ID, a.Incarnation); err != nil {
		t.Fatal(err)
	}
	if err = d.Register(ctx, a); err != nil {
		t.Fatal(err)
	}
	if r2, err := d.Resolve(ctx, "old"); err != nil || r2 != r {
		t.Fatalf("draining node lost existing route: %+v %v", r2, err)
	}
	if _, err = d.Resolve(ctx, "new"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("new route on draining node: %v", err)
	}
	register(t, d, "b", 1)
	if r2, err := d.Resolve(ctx, "new"); err != nil || r2.NodeID != "b" {
		t.Fatalf("new route: %+v %v", r2, err)
	}
}

func TestIncarnationCannotStealIdentityOrOldAssignments(t *testing.T) {
	d := testDirectory(t)
	ctx := context.Background()
	a := register(t, d, "a", 1)
	r, err := d.Resolve(ctx, "user")
	if err != nil {
		t.Fatal(err)
	}
	b := a
	b.Incarnation = uuid.NewString()
	if err = d.Register(ctx, b); !errors.Is(err, ErrConflict) {
		t.Fatalf("identity reuse before fencing: %v", err)
	}
	if err = d.Fence(ctx, a.ID, a.Incarnation, "VM confirmed stopped"); err != nil {
		t.Fatal(err)
	}
	if err = d.Register(ctx, a); !errors.Is(err, ErrStale) {
		t.Fatalf("old boot revived: %v", err)
	}
	if err = d.Register(ctx, b); err != nil {
		t.Fatal(err)
	}
	if err = d.Check(ctx, r); !errors.Is(err, ErrStale) {
		t.Fatalf("old generation revived: %v", err)
	}
	r2, err := d.Resolve(ctx, "user")
	if err != nil {
		t.Fatal(err)
	}
	if r2.Incarnation != b.Incarnation || r2.Generation != 2 {
		t.Fatalf("new generation: %+v", r2)
	}
	if err = d.Fence(ctx, a.ID, a.Incarnation, "late fencer result"); !errors.Is(err, ErrStale) {
		t.Fatalf("late fencing touched replacement: %v", err)
	}
	if err = d.Fence(ctx, b.ID, b.Incarnation, "second boot powered off"); err != nil {
		t.Fatal(err)
	}
	if err = d.Register(ctx, a); !errors.Is(err, ErrStale) {
		t.Fatalf("historical boot UUID revived after a later boot was fenced: %v", err)
	}
}

func TestValidateBackendEndpoint(t *testing.T) {
	for _, endpoint := range []string{"http://backend", "https://user:secret@backend", "https://backend/path", "https://backend?redirect=evil", "https://backend#x", "file:///tmp/backend"} {
		n := Node{ID: "backend", Incarnation: uuid.NewString(), Capacity: 1, URL: endpoint}
		if validateNode(n) == nil {
			t.Fatalf("accepted endpoint %s", endpoint)
		}
	}
}
