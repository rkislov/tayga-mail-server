package cluster

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSharedRatesRemainBoundedAcrossConcurrentBackends(t *testing.T) {
	d := testDirectory(t)
	ctx := context.Background()
	var allowed atomic.Int64
	var wg sync.WaitGroup
	for range 64 {
		wg.Go(func() {
			peer := &Directory{DB: d.DB}
			ok, err := peer.TakeRate(ctx, "smtp-user", "alice@example.test", 7, time.Minute)
			if err != nil {
				t.Error(err)
			}
			if ok {
				allowed.Add(1)
			}
		})
	}
	wg.Wait()
	if allowed.Load() != 7 {
		t.Fatalf("distributed limit amplified: %d", allowed.Load())
	}
	if ok, err := d.TakeRate(ctx, "smtp-ip", "alice@example.test", 7, time.Minute); err != nil || !ok {
		t.Fatalf("independent scope denied: %v", err)
	}
	if _, err := d.DB.Exec(`UPDATE dynamic_cluster_rate_limits SET expires_at=clock_timestamp()-interval '1 second' WHERE scope='smtp-user'`); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.TakeRate(ctx, "smtp-user", "alice@example.test", 7, time.Minute); err != nil || !ok {
		t.Fatalf("expired window did not reset: %v", err)
	}
	if _, err := d.DB.Exec(`UPDATE dynamic_cluster_rate_limits SET expires_at=clock_timestamp()-interval '1 second' WHERE scope='smtp-ip'`); err != nil {
		t.Fatal(err)
	}
	if err := d.CleanRates(ctx); err != nil {
		t.Fatal(err)
	}
	var retained int
	if err := d.DB.QueryRow(`SELECT count(*) FROM dynamic_cluster_rate_limits`).Scan(&retained); err != nil || retained != 1 {
		t.Fatalf("cleanup removed live counters: %d %v", retained, err)
	}
	if ok, err := (&Directory{}).TakeRate(ctx, "smtp-ip", "127.0.0.1", 1, time.Minute); err == nil || ok {
		t.Fatal("missing database bypassed rate limit")
	}
}
