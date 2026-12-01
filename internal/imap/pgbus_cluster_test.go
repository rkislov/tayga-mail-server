package imapserver

import (
	"context"
	"io"
	"net"
	"net/url"
	"testing"
	"time"

	"github.com/emersion/go-imap/backend"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func busTestUser(t *testing.T, st storage.Driver) {
	t.Helper()
	ctx := context.Background()
	tenant, e := st.CreateTenant(ctx, "idle")
	if e != nil {
		t.Fatal(e)
	}
	dom, e := st.CreateDomain(ctx, tenant.ID, "idle.test")
	if e != nil {
		t.Fatal(e)
	}
	user, e := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: dom.ID, Email: "same@idle.test", LocalPart: "same", Enabled: true})
	if e != nil {
		t.Fatal(e)
	}
	box, e := st.EnsureMailbox(ctx, user.ID, "INBOX", "mail")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = st.InsertMessage(ctx, &storage.Message{MailboxID: box.ID, Size: 1, FilePath: "mail/new/message", InternalDate: time.Now()}); e != nil {
		t.Fatal(e)
	}
}
func TestPGBusIsolationReconnectAndShutdown(t *testing.T) {
	st, dsn := postgresfixture.Open(t)
	other, otherDSN := postgresfixture.Open(t)
	busTestUser(t, st)
	busTestUser(t, other)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a, b, foreign := NewHub(st), NewHub(st), NewHub(other)
	busA, busB, busForeign := NewPGBus(a, st.DB(), dsn, nil), NewPGBus(b, st.DB(), dsn, nil), NewPGBus(foreign, other.DB(), otherDSN, nil)
	u, e := url.Parse(dsn)
	if e != nil {
		t.Fatal(e)
	}
	q := u.Query()
	application := "idle_bus_" + busB.NodeID()
	q.Set("application_name", application)
	u.RawQuery = q.Encode()
	busB.dsn = u.String()
	for _, bus := range []*PGBus{busA, busB, busForeign} {
		if e = bus.Start(ctx); e != nil {
			t.Fatal(e)
		}
	}
	if busA.channel != busB.channel || busA.channel == busForeign.channel {
		t.Fatal("installation scope mismatch")
	}
	updates := b.Updates()
	// Send a foreign notification first, then an in-scope marker. PostgreSQL
	// notification ordering proves foreign events were not delivered to this hub.
	busForeign.Publish("same@idle.test", "INBOX")
	busA.Publish("same@idle.test", "INBOX")
	select {
	case update := <-updates:
		if update.(*backend.MailboxUpdate).MailboxStatus.Messages != 1 {
			t.Fatal(update)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no cross-backend update")
	}
	select {
	case <-updates:
		t.Fatal("foreign installation leaked into IDLE")
	default:
	}
	serverSide, clientSide := net.Pipe()
	defer clientSide.Close()
	tracked := b.trackConnection(serverSide)
	if tracked == nil {
		t.Fatal("healthy bus rejected connection")
	}
	defer tracked.Close()
	var pid int
	if e = st.DB().QueryRowContext(ctx, `SELECT pid FROM pg_stat_activity WHERE application_name=$1`, application).Scan(&pid); e != nil {
		t.Fatal(e)
	}
	var terminated bool
	if e = st.DB().QueryRowContext(ctx, `SELECT pg_terminate_backend($1)`, pid).Scan(&terminated); e != nil || !terminated {
		t.Fatal(e, terminated)
	}
	clientSide.SetReadDeadline(time.Now().Add(3 * time.Second))
	var data [1]byte
	if _, e = clientSide.Read(data[:]); e != io.EOF {
		t.Fatal("IDLE transport survived notification gap", e)
	}
	// The listener must reconnect and subscribe again, not just close clients.
	deadline := time.Now().Add(5 * time.Second)
	for {
		b.mu.Lock()
		ready := b.busReady
		b.mu.Unlock()
		var newPID int
		err := st.DB().QueryRowContext(ctx, `SELECT pid FROM pg_stat_activity WHERE application_name=$1 AND pid<>$2`, application, pid).Scan(&newPID)
		if ready && err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("bus did not reconnect", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Barrier: wait until the resubscribe gap has been processed and actual
	// notifications flow again, without relying solely on pg_stat_activity.
	for {
		busA.Publish("same@idle.test", "INBOX")
		select {
		case <-updates:
			goto recovered
		case <-time.After(20 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatal("notifications did not resume")
		}
	}
recovered:
	serverSide, clientSide2 := net.Pipe()
	defer clientSide2.Close()
	tracked2 := b.trackConnection(serverSide)
	if tracked2 == nil {
		t.Fatal("reconnected bus rejected new connection")
	}
	defer tracked2.Close()
	cancel()
	clientSide2.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, e = clientSide2.Read(data[:]); e != io.EOF {
		t.Fatal("shutdown retained transport", e)
	}
	// Wait for this listener to release its PostgreSQL connection before fixture
	// cleanup drops the schema, rather than racing background reconnection.
	for {
		var count int
		if e = st.DB().QueryRow(`SELECT COUNT(*) FROM pg_stat_activity WHERE application_name=$1`, application).Scan(&count); e != nil {
			t.Fatal(e)
		}
		if count == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("listener leaked after cancellation")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestHubGapRejectsConnectionsAndOverflowResyncs(t *testing.T) {
	h := NewHub(nil)
	left, right := net.Pipe()
	defer right.Close()
	tracked := h.trackConnection(left)
	if tracked == nil {
		t.Fatal("local IMAP rejected connection")
	}
	defer tracked.Close()
	h.busState(false)
	right.SetReadDeadline(time.Now().Add(time.Second))
	var data [1]byte
	if _, e := right.Read(data[:]); e != io.EOF {
		t.Fatal("gap retained client", e)
	}
	left, right2 := net.Pipe()
	defer right2.Close()
	if h.trackConnection(left) != nil {
		t.Fatal("disconnected bus accepted client")
	}
	h.busState(true)
	left, right3 := net.Pipe()
	defer right3.Close()
	tracked3 := h.trackConnection(left)
	if tracked3 == nil {
		t.Fatal("recovered bus rejected client")
	}
	defer tracked3.Close()
	updates := h.Updates()
	for i := 0; i < 65; i++ {
		h.publish(&backend.MailboxUpdate{Update: backend.NewUpdate("same@idle.test", "INBOX")})
	}
	right3.SetReadDeadline(time.Now().Add(time.Second))
	if _, e := right3.Read(data[:]); e != io.EOF {
		t.Fatal("overflow silently dropped update", e)
	}
	select {
	case <-updates:
		t.Fatal("stale counts retained after resync")
	default:
	}
	left, right4 := net.Pipe()
	defer right4.Close()
	tracked4 := h.trackConnection(left)
	if tracked4 == nil {
		t.Fatal("overflow left healthy bus unavailable")
	}
	tracked4.Close()
}
