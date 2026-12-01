package cluster

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRecoveryWorkerTransfersOnlyAfterPowerOff(t *testing.T) {
	d := testDirectory(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := register(t, d, "a", 1)
	before, err := d.Resolve(ctx, "user")
	if err != nil {
		t.Fatal(err)
	}
	register(t, d, "b", 1)
	register(t, d, "c", 1)
	expire(t, d, a)
	calls := make(chan string, 4)
	f := fencerFunc(func(_ context.Context, r FenceRequest) (FenceProof, error) {
		calls <- r.Node.ID
		return FenceProof{Attempt: r.Attempt, NodeID: r.Node.ID, Incarnation: r.Node.Incarnation, PoweredOff: true, Evidence: "test VM powered off"}, nil
	})
	w := RecoveryWorker{Directory: d, Self: "b", Fencer: f, Interval: 10 * time.Millisecond}
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		after, err := d.Resolve(ctx, "user")
		if err == nil {
			if after.NodeID != "b" || after.Generation != before.Generation+1 {
				t.Fatalf("invalid transferred route: %+v", after)
			}
			break
		}
		if !errors.Is(err, ErrUnavailable) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("automatic recovery did not transfer ownership")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err = <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	close(calls)
	count := 0
	for id := range calls {
		count++
		if id != "a" {
			t.Fatalf("live node fenced: %s", id)
		}
	}
	if count != 1 {
		t.Fatalf("power isolation calls: %d", count)
	}
}
