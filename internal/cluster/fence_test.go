package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
)

type fencerFunc func(context.Context, FenceRequest) (FenceProof, error)

func (f fencerFunc) Fence(ctx context.Context, r FenceRequest) (FenceProof, error) { return f(ctx, r) }

func TestRecoveryRequiresVerifiedPowerOff(t *testing.T) {
	d := testDirectory(t)
	ctx := context.Background()
	a := register(t, d, "a", 1)
	before, err := d.Resolve(ctx, "user")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	fencer := fencerFunc(func(_ context.Context, r FenceRequest) (FenceProof, error) {
		calls++
		return FenceProof{Attempt: r.Attempt, NodeID: r.Node.ID, Incarnation: r.Node.Incarnation, PoweredOff: true, Evidence: "hypervisor inventory confirms powered off"}, nil
	})
	if err = d.Recover(ctx, a.ID, a.Incarnation, fencer); !errors.Is(err, ErrConflict) || calls != 0 {
		t.Fatalf("live VM fenced: %v calls=%d", err, calls)
	}
	expire(t, d, a)
	register(t, d, "b", 1)
	bad := fencerFunc(func(_ context.Context, r FenceRequest) (FenceProof, error) {
		return FenceProof{Attempt: r.Attempt, NodeID: r.Node.ID, Incarnation: uuid.NewString(), PoweredOff: true, Evidence: "wrong boot"}, nil
	})
	if err = d.Recover(ctx, a.ID, a.Incarnation, bad); err == nil {
		t.Fatal("incorrect fencing proof accepted")
	}
	if _, err = d.Resolve(ctx, "user"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("failed fence released ownership: %v", err)
	}
	if err = d.Recover(ctx, a.ID, a.Incarnation, fencer); err != nil {
		t.Fatal(err)
	}
	after, err := d.Resolve(ctx, "user")
	if err != nil {
		t.Fatal(err)
	}
	if after.NodeID != "b" || after.Generation != before.Generation+1 {
		t.Fatalf("unexpected new owner: %+v", after)
	}
	if err = d.Recover(ctx, a.ID, a.Incarnation, fencer); err != nil || calls != 1 {
		t.Fatalf("repeated recovery invoked power-off again: %v calls=%d", err, calls)
	}
}

func TestCommandFencerHelper(t *testing.T) {
	if len(os.Args) < 2 || os.Args[len(os.Args)-2] != "--" {
		return
	}
	var r FenceRequest
	if err := json.NewDecoder(os.Stdin).Decode(&r); err != nil {
		os.Exit(2)
	}
	p := FenceProof{Attempt: r.Attempt, NodeID: r.Node.ID, Incarnation: r.Node.Incarnation, PoweredOff: true, Evidence: "test power isolation"}
	switch os.Args[len(os.Args)-1] {
	case "bad":
		p.PoweredOff = false
	case "oversized":
		for i := 0; i < 20000; i++ {
			os.Stdout.Write([]byte("x"))
		}
		os.Exit(0)
	case "exit":
		os.Exit(3)
	}
	json.NewEncoder(os.Stdout).Encode(p)
	if os.Args[len(os.Args)-1] == "trailing" {
		os.Stdout.Write([]byte("{}"))
	}
	os.Exit(0)
}

func TestCommandFencerVerifiesStrictBoundedProof(t *testing.T) {
	r := FenceRequest{Attempt: uuid.NewString(), Node: Node{ID: "node-with-shell-metacharacters-$()", Incarnation: uuid.NewString()}}
	for _, mode := range []string{"ok", "bad", "oversized", "exit", "trailing"} {
		t.Run(mode, func(t *testing.T) {
			f := CommandFencer{Path: os.Args[0], Args: []string{"-test.run=^TestCommandFencerHelper$", "--", mode}}
			_, err := f.Fence(context.Background(), r)
			if (err == nil) != (mode == "ok") {
				t.Fatalf("mode=%s error=%v", mode, err)
			}
		})
	}
}

func TestRecoveryDoesNotBlockHealthyExistingRoutes(t *testing.T) {
	d := testDirectory(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a := register(t, d, "a", 1)
	if _, err := d.Resolve(ctx, "account-a"); err != nil {
		t.Fatal(err)
	}
	register(t, d, "b", 1)
	healthy, err := d.Resolve(ctx, "account-b")
	if err != nil || healthy.NodeID != "b" {
		t.Fatalf("route: %+v %v", healthy, err)
	}
	expire(t, d, a)
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	f := fencerFunc(func(ctx context.Context, r FenceRequest) (FenceProof, error) {
		close(entered)
		select {
		case <-ctx.Done():
			return FenceProof{}, ctx.Err()
		case <-release:
		}
		return FenceProof{Attempt: r.Attempt, NodeID: r.Node.ID, Incarnation: r.Node.Incarnation, PoweredOff: true, Evidence: "off"}, nil
	})
	go func() { done <- d.Recover(ctx, a.ID, a.Incarnation, f) }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("recovery did not start")
	}
	readCtx, stopRead := context.WithTimeout(ctx, 500*time.Millisecond)
	route, err := d.Resolve(readCtx, "account-b")
	stopRead()
	close(release)
	if err != nil || route != healthy {
		t.Fatalf("healthy account blocked by unrelated fence: %+v %v", route, err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
}
