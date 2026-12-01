package pgnotify

import (
	"context"
	"testing"
	"time"

	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestCloseDrainsFullPostgresNotificationBuffer(t *testing.T) {
	st, dsn := postgresfixture.Open(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	listener, err := Start(ctx, dsn, "test_full_notify", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if _, err = st.DB().ExecContext(ctx, `SELECT pg_notify('test_full_notify',g::text) FROM generate_series(1,256) g`); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(listener.Notify) < cap(listener.Notify) {
		if time.Now().After(deadline) {
			t.Fatal("notification buffer did not fill")
		}
		time.Sleep(time.Millisecond)
	}
	closed := make(chan struct{})
	go func() {
		listener.Close()
		for range listener.Notify {
		}
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("full notification buffer stranded lib/pq goroutine")
	}
}
