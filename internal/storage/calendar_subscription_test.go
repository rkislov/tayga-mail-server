// SPDX-License-Identifier: Apache-2.0
package storage

import "testing"

func TestCalendarSubscriptionConcurrentUpdate(t *testing.T) {
	f := newBookingFixture(t)
	ctx, s := t.Context(), f.s
	key := "calendar.subscription.test"
	if err := s.PutSetting(ctx, key, "original"); err != nil {
		t.Fatal(err)
	}
	update := func(from, to string, want bool) {
		t.Helper()
		ok, err := s.CompareAndSwapSetting(ctx, key, from, to)
		if err != nil || ok != want {
			t.Fatal("unexpected subscription write", ok, err)
		}
	}
	update("original", "fresh", true)
	update("original", "late", false)
	update("fresh", "", true)
	update("fresh", "after-disconnect", false)
	if got, _, err := s.GetSetting(ctx, key); err != nil || got != "" {
		t.Fatal("disconnection lost", err)
	}
}
