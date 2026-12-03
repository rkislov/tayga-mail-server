package main

import (
	"context"
	"errors"
	"github.com/tayga/tms/internal/notify"
	"log/slog"
	"time"
)

// SMTP notification enqueue is best effort until the SQL journal commits.
// UI journal delivery must not hold DATA open after mail has been committed.
func mailNotificationSink(ctx context.Context, publish func(context.Context, string, notify.Event) error) func(string, notify.Event) error {
	type item struct {
		user  string
		event notify.Event
	}
	queue := make(chan item, 128)
	for range 2 {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case next := <-queue:
					if ctx.Err() != nil {
						return
					}
					deadline, cancel := context.WithTimeout(ctx, 5*time.Second)
					err := publish(deadline, next.user, next.event)
					cancel()
					if err != nil && ctx.Err() == nil {
						slog.Warn("mail notification delivery failed; mailbox remains available", "error", err)
					}
				}
			}
		}()
	}
	return func(user string, event notify.Event) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		select {
		case queue <- item{user, event}:
			return nil
		default:
			return errors.New("mail notification queue full")
		}
	}
}
