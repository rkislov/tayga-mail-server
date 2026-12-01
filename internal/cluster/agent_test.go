package cluster

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestAgentStopsWritersAfterFencing(t *testing.T) {
	d := testDirectory(t)
	d.Timeout = time.Second
	n := Node{ID: "a", Incarnation: uuid.NewString(), URL: "https://a:8443", Capacity: 1}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := make(chan error, 1)
	done := make(chan error, 1)
	agent := Agent{Directory: d, Node: n, Interval: 10 * time.Millisecond, Stop: func(err error) { stopped <- err }}
	go func() { done <- agent.Run(ctx) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		nodes, err := d.Nodes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(nodes) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("agent did not register")
		}
		time.Sleep(time.Millisecond)
	}
	route, err := d.Resolve(ctx, "user")
	if err != nil {
		t.Fatal(err)
	}
	gate := WriterGate{Directory: d, Node: n, Resolve: d.Resolve}
	if err = gate.AllowWrite(ctx, "user"); err != nil {
		t.Fatal(err)
	}
	if err = d.Fence(ctx, n.ID, n.Incarnation, "test infrastructure power-off report"); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
		if !errors.Is(err, ErrStale) {
			t.Fatalf("agent error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("agent did not stop after loss of ownership")
	}
	select {
	case err = <-stopped:
		if !errors.Is(err, ErrStale) {
			t.Fatalf("stop reason: %v", err)
		}
	default:
		t.Fatal("agent returned without stopping application writers")
	}
	if err = gate.AllowWrite(context.Background(), "user"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("fenced writer allowed: %v", err)
	}
	if err = d.Check(context.Background(), route); !errors.Is(err, ErrStale) {
		t.Fatalf("old route survived: %v", err)
	}
}

func TestAgentStorageFailureStopsBeforeRegistration(t *testing.T) {
	failure := errors.New("shared volume unavailable")
	var stopped error
	a := Agent{Directory: &Directory{}, Interval: time.Millisecond, Before: func(context.Context) error { return failure }, Stop: func(err error) { stopped = err }}
	if err := a.Run(context.Background()); !errors.Is(err, failure) || !errors.Is(stopped, failure) {
		t.Fatalf("storage failure did not stop agent: %v %v", err, stopped)
	}
}

func TestAgentStorageFailurePreventsNextHeartbeat(t *testing.T) {
	d := testDirectory(t)
	d.Timeout = time.Second
	failure := errors.New("shared volume lost")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var stopped error
	var before []Node
	checks := 0
	a := Agent{Directory: d, Node: Node{ID: "volume-test", Incarnation: uuid.NewString(), URL: "https://a:8443", Capacity: 1}, Interval: 10 * time.Millisecond,
		Stop: func(err error) { stopped = err },
		Before: func(ctx context.Context) error {
			checks++
			if checks == 1 {
				return nil
			}
			var err error
			before, err = d.Nodes(ctx)
			if err != nil {
				return err
			}
			return failure
		},
	}
	if err := a.Run(ctx); !errors.Is(err, failure) || !errors.Is(stopped, failure) {
		t.Fatalf("storage failure did not stop heartbeat: %v %v", err, stopped)
	}
	after, err := d.Nodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != 1 || len(after) != 1 || !after[0].Heartbeat.Equal(before[0].Heartbeat) {
		t.Fatalf("heartbeat advanced after failed storage check: before=%v after=%v", before, after)
	}
}

func TestAgentRequiresFailClosedStopAndShortHeartbeat(t *testing.T) {
	for _, agent := range []*Agent{
		{},
		{Directory: &Directory{}, Stop: func(error) {}, Interval: time.Minute},
	} {
		if err := agent.Run(context.Background()); err == nil {
			t.Fatal("invalid agent configuration accepted")
		}
	}
}
