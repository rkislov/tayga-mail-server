package cluster

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestFencedAssignmentsRecoverWithoutUserRequestsOrFencer(t *testing.T) {
	d := testDirectory(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := register(t, d, "a", 1)
	if _, err := d.DB.Exec(`INSERT INTO dynamic_cluster_accounts(account_id,node_id,incarnation,generation) SELECT 'mail:synthetic-'||lpad(i::text,5,'0'),$1,$2,1 FROM generate_series(1,8000) i`, a.ID, a.Incarnation); err != nil {
		t.Fatal(err)
	}
	register(t, d, "b", 1)
	register(t, d, "c", 2)
	healthy, err := d.Resolve(ctx, "healthy")
	if err != nil {
		t.Fatal(err)
	}
	expire(t, d, a)
	report, err := d.ReassignFenced(ctx, 256)
	if err != nil || report.Transferred != 0 {
		t.Fatalf("timeout released unproven owner: %+v %v", report, err)
	}
	inspection, err := d.Inspect(ctx, "mail:synthetic-00001")
	if err != nil || inspection.AwaitingFencing != 8000 || inspection.Assignment.State != "awaiting_fencing" {
		t.Fatalf("unfenced inspection: %+v %v", inspection, err)
	}
	worker := RecoveryWorker{Directory: d, Self: "b", Interval: 10 * time.Millisecond}
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	if err = d.Fence(ctx, a.ID, a.Incarnation, "test: exact VM boot powered off"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		var pending int
		if err = d.DB.QueryRow(`SELECT count(*) FROM dynamic_cluster_accounts WHERE node_id=$1 AND incarnation=$2`, a.ID, a.Incarnation).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		if pending == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("background assignments stuck: %d", pending)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err = <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	inspection, err = d.Inspect(context.Background(), healthy.Account)
	if err != nil {
		t.Fatal(err)
	}
	if inspection.AwaitingReassignment != 0 || inspection.AvailableAssignments != 8001 || inspection.Assignment.Generation != healthy.Generation || inspection.Assignment.NodeID != healthy.NodeID {
		t.Fatalf("healthy route or recovered assignments changed incorrectly: %+v", inspection)
	}
	var wrong int
	if err = d.DB.QueryRow(`SELECT count(*) FROM dynamic_cluster_accounts WHERE account_id LIKE 'mail:synthetic-%' AND generation<>2`).Scan(&wrong); err != nil || wrong != 0 {
		t.Fatalf("generation not advanced exactly once: %d %v", wrong, err)
	}
	var b, c int64
	for _, n := range inspection.Nodes {
		if n.ID == "b" {
			b = n.Accounts
		}
		if n.ID == "c" {
			c = n.Accounts
		}
	}
	if c < 2*b-2 || c > 2*b+2 {
		t.Fatalf("capacity weights ignored: b=%d c=%d", b, c)
	}
}

func TestReassignmentSkipsLockedRoutesWithoutBlockingDirectory(t *testing.T) {
	d := testDirectory(t)
	ctx := context.Background()
	a := register(t, d, "a", 1)
	before, err := d.Resolve(ctx, "locked")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.Resolve(ctx, "other"); err != nil {
		t.Fatal(err)
	}
	register(t, d, "b", 1)
	if err = d.Fence(ctx, a.ID, a.Incarnation, "test stopped"); err != nil {
		t.Fatal(err)
	}
	tx, err := d.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var key string
	if err = tx.QueryRow(`SELECT account_id FROM dynamic_cluster_accounts WHERE account_id='locked' FOR SHARE`).Scan(&key); err != nil {
		t.Fatal(err)
	}
	report, err := d.ReassignFenced(ctx, 10)
	if err != nil || report.Transferred != 1 || report.Remaining != 1 {
		t.Fatalf("locked batch: %+v %v", report, err)
	}
	deadline, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err = d.Resolve(deadline, "locked"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("locked route blocked metadata controller: %v", err)
	}
	if _, err = d.Resolve(deadline, "new-user"); err != nil {
		t.Fatalf("unrelated assignment blocked: %v", err)
	}
	tx.Rollback()
	report, err = d.ReassignFenced(ctx, 10)
	if err != nil || report.Transferred != 1 || report.Remaining != 0 {
		t.Fatalf("released route not transferred: %+v %v", report, err)
	}
	after, err := d.Resolve(ctx, "locked")
	if err != nil || after.Generation != before.Generation+1 {
		t.Fatalf("bad final route: %+v %v", after, err)
	}
}

func TestInspectionNeverCreatesOrTransfersAssignments(t *testing.T) {
	d := testDirectory(t)
	ctx := context.Background()
	a := register(t, d, "a", 1)
	for _, account := range []string{"missing", AuthIngressAccount, MailIngressAccount} {
		view, err := d.Inspect(ctx, account)
		if err != nil || view.TotalAssignments != 0 {
			t.Fatalf("inspect mutated directory: %+v %v", view, err)
		}
	}
	if _, err := d.Resolve(ctx, AuthIngressAccount); err == nil {
		t.Fatal("transport account persisted")
	}
	old, err := d.Resolve(ctx, "user")
	if err != nil {
		t.Fatal(err)
	}
	register(t, d, "b", 1)
	if err = d.Fence(ctx, a.ID, a.Incarnation, "test stopped"); err != nil {
		t.Fatal(err)
	}
	if err = d.Register(ctx, Node{ID: a.ID, Incarnation: uuid.NewString(), URL: a.URL, Capacity: 1}); err != nil {
		t.Fatal(err)
	}
	view, err := d.Inspect(ctx, "user")
	if err != nil || view.Assignment.State != "awaiting_reassignment" || view.Assignment.Generation != old.Generation || view.AwaitingReassignment != 1 {
		t.Fatalf("inspection transferred old boot: %+v %v", view, err)
	}
	report, err := d.ReassignFenced(ctx, 10)
	if err != nil || report.Transferred != 1 {
		t.Fatalf("new boot hid old proof: %+v %v", report, err)
	}
}

func TestRetireLiveBootAndResumeOnlyHealthyDrain(t *testing.T) {
	d := testDirectory(t)
	ctx := context.Background()
	a := register(t, d, "a", 1)
	old, err := d.Resolve(ctx, "user")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	fencer := fencerFunc(func(_ context.Context, r FenceRequest) (FenceProof, error) {
		calls++
		if r.Node.State != "draining" {
			t.Error("drain not committed before power-off")
		}
		return FenceProof{Attempt: r.Attempt, NodeID: r.Node.ID, Incarnation: r.Node.Incarnation, PoweredOff: true, Evidence: "test power-off"}, nil
	})
	if err = d.Retire(ctx, a.ID, a.Incarnation, fencer); !errors.Is(err, ErrNoStandby) || calls != 0 {
		t.Fatalf("last backend retired: %d %v", calls, err)
	}
	register(t, d, "b", 1)
	if err = d.Retire(ctx, a.ID, "wrong-boot", fencer); !errors.Is(err, ErrStale) || calls != 0 {
		t.Fatalf("wrong boot fenced: %v", err)
	}
	fail := fencerFunc(func(context.Context, FenceRequest) (FenceProof, error) {
		return FenceProof{}, errors.New("platform unavailable")
	})
	if err = d.Retire(ctx, a.ID, a.Incarnation, fail); err == nil {
		t.Fatal("failed platform action accepted")
	}
	view, err := d.Inspect(ctx, "user")
	if err != nil || view.Nodes[0].State != "draining" || view.Assignment.State != "available" {
		t.Fatalf("failed retirement released writer: %+v %v", view, err)
	}
	if err = d.Resume(ctx, a.ID, a.Incarnation); err != nil {
		t.Fatal(err)
	}
	if err = d.Retire(ctx, a.ID, a.Incarnation, fencer); err != nil {
		t.Fatal(err)
	}
	if err = d.Resume(ctx, a.ID, a.Incarnation); !errors.Is(err, ErrStale) {
		t.Fatalf("fenced boot resumed: %v", err)
	}
	if err = d.Retire(ctx, a.ID, a.Incarnation, fencer); err != nil || calls != 1 {
		t.Fatalf("retirement not idempotent: %d %v", calls, err)
	}
	report, err := d.ReassignFenced(ctx, 10)
	if err != nil || report.Transferred != 1 {
		t.Fatal(report, err)
	}
	after, err := d.Resolve(ctx, old.Account)
	if err != nil || after.NodeID != "b" || after.Generation != old.Generation+1 {
		t.Fatalf("retired route unavailable: %+v %v", after, err)
	}
}
