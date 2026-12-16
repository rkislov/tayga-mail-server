package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func TestChatPolling(t *testing.T) {
	for _, tc := range []struct {
		err  error
		wait time.Duration
	}{
		{nil, 6 * time.Second}, {fmt.Errorf("offline: %w", unavailable), 6 * time.Second},
		{statusError(408), 12 * time.Second}, {statusError(503), 12 * time.Second}, {statusError(429), 30 * time.Second},
		{context.Canceled, 0}, {noCache, 0}, {statusError(401), 0}, {statusError(403), 0}, {statusError(404), 0},
	} {
		if got := chatPollDelay(tc.err); got != tc.wait {
			t.Errorf("%v: wait %s, expected %s", tc.err, got, tc.wait)
		}
	}
}

func TestChatHistoryRefreshAndRevocation(t *testing.T) {
	var step atomic.Int32
	c := testAPI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case mm + "users/ids":
			fmt.Fprint(w, `[{"id":"u","nickname":"Коллега"}]`)
		case mm + "channels/room/posts":
			if r.Method != "GET" || r.URL.Query().Get("per_page") != "50" {
				t.Errorf("history request: %s %s", r.Method, r.URL)
			}
			switch n := step.Load(); n {
			case 1:
				w.WriteHeader(http.StatusServiceUnavailable)
			case 3:
				w.WriteHeader(http.StatusForbidden)
			default:
				fmt.Fprintf(w, `{"order":["b","a"],"posts":{"b":{"id":"b","user_id":"u","message":"same","create_at":3},"a":{"id":"a","user_id":"u","message":"revision%d","create_at":1}}}`, n)
			}
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
		}
	}))
	c.Verified = time.Now()
	original, e := c.history("room")
	if e != nil || len(original.Posts) != 2 || original.Posts[0].ID != "a" {
		t.Fatalf("history: %v %v", original, e)
	}
	step.Store(1)
	if _, e = c.history("room"); chatPollDelay(e) <= 0 || e == nil {
		t.Fatalf("transient failure: %v", e)
	}
	c.offline = true
	cached, e := c.history("room")
	if e != nil || !original.equal(cached) {
		t.Fatalf("cached: %v %v", cached, e)
	}
	c.offline = false
	step.Store(2)
	updated, e := c.history("room")
	if e != nil || original.equal(updated) || len(updated.Posts) != 2 || updated.Posts[0].Message != "revision2" {
		t.Fatalf("stale history: %v %v", updated, e)
	}
	step.Store(3)
	if _, e = c.history("room"); !errors.Is(e, statusError(403)) {
		t.Fatalf("revocation: %v", e)
	}
	c.offline = true
	if _, e = c.history("room"); !errors.Is(e, noCache) {
		t.Fatalf("revoked history remained available: %v", e)
	}
}

func TestChatDirect(t *testing.T) {
	c := testAPI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case mm + "users/email/pilot@example.test":
			fmt.Fprint(w, `{"id":"peer","nickname":"Пилот"}`)
		case mm + "channels/direct":
			var members []string
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&members) != nil || !slices.Equal(members, []string{"me", "peer"}) {
				t.Errorf("wrong participants %v", members)
			}
			fmt.Fprint(w, `{"id":"dm","type":"D","name":"me__peer"}`)
		case mm + "users/email/missing@example.test":
			http.NotFound(w, r)
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
		}
	}))
	ch, e := c.direct("me", "Пилот <pilot@example.test>")
	if e != nil || ch.Display != "Пилот" || ch.ID != "dm" {
		t.Fatalf("direct: %v %v", ch, e)
	}
	if _, e = c.direct("me", "missing@example.test"); !errors.Is(e, statusError(404)) {
		t.Fatalf("unknown user: %v", e)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c.ctx = ctx
	if _, e = c.direct("me", "pilot@example.test"); e == nil {
		t.Fatal("cancelled direct chat succeeded")
	}
}
