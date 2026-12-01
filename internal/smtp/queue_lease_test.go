package smtp

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

type lostLeaseStore struct {
	storage.Driver
	renewals int
}

func (s *lostLeaseStore) RenewOutboundLease(ctx context.Context, it *storage.OutboundItem) error {
	s.renewals++
	if s.renewals > 1 {
		return storage.ErrJobLease
	}
	return s.Driver.RenewOutboundLease(ctx, it)
}

type waitContextSender struct {
	started chan struct{}
	stopped chan struct{}
}

func (s *waitContextSender) Send(string, []string, []byte) error {
	return errors.New("context transport required")
}
func (s *waitContextSender) SendTraceContext(ctx context.Context, _ string, _ []string, _ []byte, _ *deliveryTrace) error {
	close(s.started)
	<-ctx.Done()
	close(s.stopped)
	return ctx.Err()
}
func TestOutboundLostLeaseCancelsTransport(t *testing.T) {
	ctx := context.Background()
	st, e := storage.Open(ctx, config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "lease.db")}})
	if e != nil {
		t.Fatal(e)
	}
	defer st.Close()
	item, e := st.EnqueueOutbound(ctx, &storage.OutboundItem{EnvelopeTo: "outside@example.net", Data: []byte("Subject: mail\r\n\r\nbody")})
	if e != nil {
		t.Fatal(e)
	}
	items, e := st.ClaimOutboundDue(ctx, 1)
	if e != nil || len(items) != 1 {
		t.Fatal(e, len(items))
	}
	sender := &waitContextSender{started: make(chan struct{}), stopped: make(chan struct{})}
	wrapped := &lostLeaseStore{Driver: st}
	q := newOutboundQueue(wrapped, sender, nil, nil, "test", QueueConfig{}, nil)
	done := make(chan struct{})
	runCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	go func() { defer close(done); q.process(runCtx, items[0]) }()
	select {
	case <-sender.started:
	case <-time.After(5 * time.Second):
		cancel()
		<-done
		t.Fatal("send not started")
	}
	<-done
	select {
	case <-sender.stopped:
	default:
		t.Fatal("network operation survived lost lease")
	}
	if wrapped.renewals != 2 {
		t.Fatalf("renewals=%d", wrapped.renewals)
	}
	current, e := st.GetOutbound(ctx, item.ID)
	if e != nil || current.Attempts != 0 {
		t.Fatal("lost lease acknowledged or retried send", e, current)
	}
}

func TestRelayContextClosesUnresponsivePeer(t *testing.T) {
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer listener.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, e := listener.Accept()
		if e == nil {
			accepted <- c
		}
	}()
	relay := newOutboundRelay(config.SMTPRelayConfig{Host: listener.Addr().String()}, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- relay.SendTraceContext(ctx, "a@example.test", []string{"b@example.net"}, []byte("data"), nil)
	}()
	var peer net.Conn
	select {
	case peer = <-accepted:
		defer peer.Close()
	case <-time.After(5 * time.Second):
		t.Fatal("no connection")
	}
	cancel()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("canceled send succeeded")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SMTP greeting wait ignored cancellation")
	}
}
