package spam

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

type learningPG struct {
	store          *storage.Store
	mail           *mailstore.Store
	tenant, domain string
}

func newLearningPG(t *testing.T) *learningPG {
	t.Helper()
	driver, _ := postgresfixture.Open(t)
	st := driver.(*storage.Store)
	ctx := context.Background()
	tenant, err := st.CreateTenant(ctx, "learning")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := st.CreateDomain(ctx, tenant.ID, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	st.SetSpamLearningPolicy(func() (bool, string) { return true, "Junk" })
	return &learningPG{st, mailstore.New(filepath.Join(t.TempDir(), "mail")), tenant.ID, domain.ID}
}

func (f *learningPG) user(t *testing.T, name string) (*storage.User, *storage.Mailbox, *storage.Mailbox) {
	t.Helper()
	ctx := context.Background()
	u, err := f.store.CreateUser(ctx, &storage.User{TenantID: f.tenant, DomainID: f.domain, Email: name + "@example.com", LocalPart: name, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	inbox, err := f.store.EnsureMailbox(ctx, u.ID, "INBOX", "")
	if err != nil {
		t.Fatal(err)
	}
	junk, err := f.store.EnsureMailbox(ctx, u.ID, "Junk", "")
	if err != nil {
		t.Fatal(err)
	}
	return u, inbox, junk
}

func (f *learningPG) message(t *testing.T, u *storage.User, inbox, junk *storage.Mailbox) *storage.Message {
	t.Helper()
	ctx := context.Background()
	path, size, err := f.mail.Deliver(u.Email, "INBOX", []byte("From: sender@example.net\r\nSubject: Learning fixture\r\n\r\nBody\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := f.store.InsertMessage(ctx, &storage.Message{MailboxID: inbox.ID, FilePath: path, Size: size})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.MoveMessage(ctx, m.ID, junk.ID); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestClusterLearningContinuesWithoutWorkspaceAndRecoversAfterFence(t *testing.T) {
	f := newLearningPG(t)
	ctx := context.Background()
	d := &cluster.Directory{DB: f.store.DB(), Timeout: time.Minute}
	if err := d.Init(ctx); err != nil {
		t.Fatal(err)
	}
	register := func(id string) cluster.Node {
		t.Helper()
		n := cluster.Node{ID: id, Incarnation: uuid.NewString(), URL: "https://" + id + ":8443", Capacity: 1}
		if err := d.Register(ctx, n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	a := register("a")
	alice, ai, aj := f.user(t, "alice")
	if _, err := d.Resolve(ctx, "mail:"+alice.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Resolve(ctx, "service:workspace"); err != nil {
		t.Fatal(err)
	}
	for range 30 {
		f.message(t, alice, ai, aj)
	}
	b := register("b")
	bob, bi, bj := f.user(t, "bob")
	if r, err := d.Resolve(ctx, "mail:"+bob.ID); err != nil || r.NodeID != b.ID {
		t.Fatalf("second owner: %+v %v", r, err)
	}
	f.message(t, bob, bi, bj)
	requests := make(chan string, 64)
	controller := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		requests <- r.Header.Get("User")
		io.WriteString(w, `{"success":true}`)
	}))
	defer controller.Close()
	cfg := config.SpamConfig{Enabled: true, Backend: "rspamd"}
	cfg.Learning.URL = controller.URL
	worker := func(n cluster.Node) *LearningWorker {
		return &LearningWorker{Store: f.store, Mailstore: f.mail, Config: func() config.SpamConfig { return cfg }, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Jobs: func(ctx context.Context) ([]storage.SpamLearningJob, error) {
			return f.store.DueSpamLearningForNode(ctx, n.ID, n.Incarnation)
		}, Writers: cluster.WriterGate{Directory: d, Node: n, Resolve: func(ctx context.Context, id string) (cluster.Route, error) { return d.Resolve(ctx, "mail:"+id) }}}
	}
	wa, wb := worker(a), worker(b)
	if _, err := f.store.DB().Exec(`UPDATE dynamic_cluster_nodes SET heartbeat=clock_timestamp()-interval '10 minutes' WHERE node_id=$1`, a.ID); err != nil {
		t.Fatal(err)
	}
	wa.Process(ctx)
	if len(requests) != 0 {
		t.Fatal("expired owner contacted learning controller")
	}
	wb.Refresh = func(context.Context) error { return errors.New("settings unavailable") }
	wb.Process(ctx)
	if len(requests) != 0 {
		t.Fatal("learning continued after settings refresh failed")
	}
	wb.Refresh = nil
	wb.Process(ctx)
	if len(requests) != 1 || <-requests != bob.Email {
		t.Fatal("foreign backlog blocked healthy owner")
	}
	if _, err := d.Resolve(ctx, "service:workspace"); !errors.Is(err, cluster.ErrUnavailable) {
		t.Fatalf("workspace transferred before fencing: %v", err)
	}
	if err := d.Fence(ctx, a.ID, a.Incarnation, "test: old learning worker stopped"); err != nil {
		t.Fatal(err)
	}
	if r, err := d.Resolve(ctx, "mail:"+alice.ID); err != nil || r.NodeID != b.ID {
		t.Fatalf("new learning owner: %+v %v", r, err)
	}
	wb.Process(ctx)
	wb.Process(ctx)
	if len(requests) != 30 {
		t.Fatalf("pending learning not recovered: %d", len(requests))
	}
	for range 30 {
		if <-requests != alice.Email {
			t.Fatal("foreign account training")
		}
	}
	wa.Process(ctx)
	if len(requests) != 0 {
		t.Fatal("fenced worker still trained")
	}
}

func TestLearningLeasePreventsStaleOrDuplicateAcknowledgements(t *testing.T) {
	f := newLearningPG(t)
	ctx := context.Background()
	u, inbox, junk := f.user(t, "owner")
	m := f.message(t, u, inbox, junk)
	jobs, err := f.store.DueSpamLearning(ctx)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("learning queue: %v", err)
	}
	winners := make(chan storage.SpamLearningJob, 16)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			j := jobs[0]
			ok, e := f.store.ClaimSpamLearning(ctx, &j)
			if e != nil {
				t.Error(e)
			}
			if ok {
				winners <- j
			}
		})
	}
	wg.Wait()
	if len(winners) != 1 {
		t.Fatalf("concurrent learning claims: %d", len(winners))
	}
	old := <-winners
	if _, err = f.store.DB().Exec(`UPDATE spam_learning_jobs SET lease_until=0 WHERE message_id=$1`, m.ID); err != nil {
		t.Fatal(err)
	}
	current := jobs[0]
	if ok, e := f.store.ClaimSpamLearning(ctx, &current); e != nil || !ok || current.LeaseToken == old.LeaseToken {
		t.Fatalf("replacement lease: %v %v", ok, e)
	}
	if err = f.store.FinishSpamLearning(ctx, old, "spam", ""); !errors.Is(err, storage.ErrSpamLearningLease) {
		t.Fatalf("stale worker acknowledged: %v", err)
	}
	var token string
	if err = f.store.DB().QueryRow(`SELECT lease_token FROM spam_learning_jobs WHERE message_id=$1 AND lease_until>extract(epoch FROM clock_timestamp())`, m.ID).Scan(&token); err != nil || token != current.LeaseToken {
		t.Fatalf("stale acknowledgement released another lease: %q %v", token, err)
	}
	acks := make(chan error, 16)
	for range 16 {
		wg.Go(func() { acks <- f.store.FinishSpamLearning(ctx, current, "spam", "") })
	}
	wg.Wait()
	successes := 0
	for range 16 {
		e := <-acks
		if e == nil {
			successes++
		} else if !errors.Is(e, storage.ErrSpamLearningLease) {
			t.Fatal(e)
		}
	}
	if successes != 1 {
		t.Fatalf("duplicate acknowledgements counted: %d", successes)
	}
	var count int
	if err = f.store.DB().QueryRow(`SELECT sum(count) FROM protection_counters WHERE kind='learning'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("learning counter=%d err=%v", count, err)
	}
	if _, err = f.store.MoveMessage(ctx, m.ID, inbox.ID); err != nil {
		t.Fatal(err)
	}
	jobs, err = f.store.DueSpamLearning(ctx)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("correction queue: %v", err)
	}
	correction := jobs[0]
	if ok, e := f.store.ClaimSpamLearning(ctx, &correction); e != nil || !ok {
		t.Fatalf("correction claim: %v %v", ok, e)
	}
	if _, err = f.store.DB().Exec(`UPDATE spam_learning_jobs SET lease_until=0 WHERE message_id=$1`, m.ID); err != nil {
		t.Fatal(err)
	}
	if e := f.store.FinishSpamLearning(ctx, correction, "ham", ""); !errors.Is(e, storage.ErrSpamLearningLease) {
		t.Fatalf("expired lease acknowledged: %v", e)
	}
}

func TestLearningDoesNotTrainMessageMovedToAnotherAccount(t *testing.T) {
	f := newLearningPG(t)
	ctx := context.Background()
	u, inbox, junk := f.user(t, "original")
	m := f.message(t, u, inbox, junk)
	_, otherInbox, _ := f.user(t, "other")
	if _, err := f.store.MoveMessage(ctx, m.ID, otherInbox.ID); err != nil {
		t.Fatal(err)
	}
	requests := make(chan struct{}, 1)
	controller := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- struct{}{}
		io.WriteString(w, `{"success":true}`)
	}))
	defer controller.Close()
	cfg := config.SpamConfig{Enabled: true, Backend: "rspamd"}
	cfg.Learning.URL = controller.URL
	w := &LearningWorker{Store: f.store, Mailstore: f.mail, Config: func() config.SpamConfig { return cfg }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	w.Process(ctx)
	if len(requests) != 0 {
		t.Fatal("old account trained another account's message")
	}
	var skipped int
	if err := f.store.DB().QueryRow(`SELECT sum(count) FROM protection_counters WHERE outcome='skipped'`).Scan(&skipped); err != nil || skipped != 1 {
		t.Fatalf("stale ownership not skipped: %d %v", skipped, err)
	}
}
