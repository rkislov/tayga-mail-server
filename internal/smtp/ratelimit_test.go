package smtp

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSharedRateFailureNeverFallsBackToLocalAllowance(t *testing.T) {
	failure := errors.New("database unavailable")
	r := newRateLimiter(100, time.Minute)
	r.shared = func(context.Context, string) (bool, error) { return false, failure }
	if allowed, err := r.Check(context.Background(), "client"); allowed || !errors.Is(err, failure) {
		t.Fatalf("shared counter bypassed: %v %v", allowed, err)
	}
	if len(r.hits) != 0 {
		t.Fatal("local counter was used after shared failure")
	}
}

func TestRateLimiter(t *testing.T) {
	r := newRateLimiter(2, time.Minute)
	if !r.Allow("a") || !r.Allow("a") {
		t.Fatal("first two should pass")
	}
	if r.Allow("a") {
		t.Fatal("third should fail")
	}
	if !r.Allow("b") {
		t.Fatal("other key ok")
	}
	if newRateLimiter(0, time.Minute) != nil {
		t.Fatal("zero limit disables")
	}
}
