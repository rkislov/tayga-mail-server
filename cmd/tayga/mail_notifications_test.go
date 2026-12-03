package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tayga/tms/internal/notify"
)

func TestMailNotificationBackpressureDoesNotBlockDelivery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{}, 2)
	finished := make(chan struct{}, 2)
	sink := mailNotificationSink(ctx, func(ctx context.Context, user string, event notify.Event) error {
		entered <- struct{}{}
		<-ctx.Done()
		finished <- struct{}{}
		return ctx.Err()
	})
	for range 2 {
		if err := sink("user", notify.Event{}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("notification worker did not start")
		}
	}
	for range 128 {
		if err := sink("user", notify.Event{}); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	go func() { done <- sink("user", notify.Event{}) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("notification queue is unbounded")
		}
	case <-time.After(time.Second):
		t.Fatal("SMTP blocked behind a stopped workspace")
	}
	cancel()
	for range 2 {
		select {
		case <-finished:
		case <-time.After(3 * time.Second):
			t.Fatal("notification worker did not stop")
		}
	}
	if err := sink("user", notify.Event{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("notification accepted after shutdown: %v", err)
	}
}
