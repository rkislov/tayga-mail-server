package migrate

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap"
	"github.com/emersion/go-imap/backend/memory"
	imapserver "github.com/emersion/go-imap/server"
	"github.com/google/uuid"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

type interruptedImport struct {
	cancel     context.CancelFunc
	deliveries int
}

func (r *interruptedImport) Route(op mailstore.Operation) (mailstore.Result, bool, error) {
	if op.Kind == "deliver" {
		r.deliveries++
		if r.deliveries == 2 {
			r.cancel()
			return mailstore.Result{}, true, context.Canceled
		}
	}
	return mailstore.Result{}, false, nil
}

func TestClusterIMAPImportResumesAfterFenceWithoutRevivingDeletedMail(t *testing.T) {
	ctx := context.Background()
	driver, dsn := postgresfixture.Open(t)
	d := &cluster.Directory{DB: driver.DB(), Timeout: time.Minute}
	if err := d.Init(ctx); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Storage = config.StorageConfig{Driver: "postgres", Postgres: config.PostgresConfig{DSN: dsn}}
	cfg.Cluster.MailSharding = true
	cfg.Server.SecretsKey = "import-test-shared-key"
	cfg.Mailstore.Root = filepath.Join(t.TempDir(), "mail")
	tenant, err := driver.CreateTenant(ctx, "import")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := driver.CreateDomain(ctx, tenant.ID, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	u, err := driver.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: "owner@example.com", LocalPart: "owner", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	register := func(id string) cluster.Node {
		t.Helper()
		n := cluster.Node{ID: id, Incarnation: uuid.NewString(), URL: "https://" + id + ":8443", Capacity: 1}
		if e := d.Register(ctx, n); e != nil {
			t.Fatal(e)
		}
		return n
	}
	service := func(n cluster.Node) *Service {
		t.Helper()
		s, e := New(cfg, nil, driver, mailstore.New(cfg.Mailstore.Root))
		if e != nil {
			t.Fatal(e)
		}
		gate := cluster.WriterGate{Directory: d, Node: n, Resolve: func(ctx context.Context, id string) (cluster.Route, error) { return d.Resolve(ctx, "mail:"+id) }}
		if e = s.SetClusterImports(n, gate); e != nil {
			t.Fatal(e)
		}
		return s
	}
	a := register("a")
	sa := service(a)
	if _, err = d.Resolve(ctx, "mail:"+u.ID); err != nil {
		t.Fatal(err)
	}
	be := memory.New()
	source, _ := be.Login(nil, "username", "password")
	if err = source.CreateMailbox("Archive"); err != nil {
		t.Fatal(err)
	}
	box, err := source.GetMailbox("Archive")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		raw := fmt.Sprintf("From: source@example.net\r\nSubject: Message %d\r\nMessage-ID: <import-%d@example.net>\r\n\r\nBody %d\r\n", i, i, i)
		if err = box.CreateMessage([]string{imap.SeenFlag}, time.Now(), bytes.NewBufferString(raw)); err != nil {
			t.Fatal(err)
		}
	}
	srv := imapserver.New(be)
	srv.AllowInsecureAuth = true
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	go srv.Serve(ln)
	host, portText, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portText)
	tlsOn := false
	created, err := sa.CreateJob(ctx, u.ID, CreateRequest{Kind: KindIMAP, Host: host, Port: port, TLS: &tlsOn, Username: "username", Password: "password", Options: []byte(`{"folders":["Archive"]}`)})
	if err != nil {
		t.Fatal(err)
	}
	old, err := sa.claimPending(ctx)
	if err != nil || old == nil || old.ID != created.ID {
		t.Fatalf("claim: %+v %v", old, err)
	}
	if _, err = driver.DB().Exec(`UPDATE migration_jobs SET lease_until=floor(extract(epoch FROM clock_timestamp()))::bigint+15 WHERE id=$1`, old.ID); err != nil {
		t.Fatal(err)
	}
	if err = sa.renewImportLease(ctx, old); err != nil {
		t.Fatal(err)
	}
	var remaining int64
	if err = driver.DB().QueryRow(`SELECT lease_until-floor(extract(epoch FROM clock_timestamp()))::bigint FROM migration_jobs WHERE id=$1`, old.ID).Scan(&remaining); err != nil || remaining < 50 {
		t.Fatalf("lease not renewed: %d %v", remaining, err)
	}
	abort, stop := context.WithCancel(ctx)
	defer stop()
	sa.ms.SetRouter(&interruptedImport{cancel: stop})
	sa.runJob(abort, old)
	state, err := sa.getJobInternal(ctx, old.ID)
	if err != nil || state.Status != StatusRunning || state.Copied != 1 {
		t.Fatalf("interrupted durable progress: %+v %v", state, err)
	}
	local, err := driver.GetMailbox(ctx, u.ID, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	messages, err := driver.ListMessages(ctx, local.ID)
	if err != nil || len(messages) != 1 {
		t.Fatalf("initial copies: %d %v", len(messages), err)
	}
	if err = driver.DeleteMessage(ctx, messages[0].ID); err != nil {
		t.Fatal(err)
	}
	if err = sa.ms.Local().Delete(messages[0].FilePath); err != nil {
		t.Fatal(err)
	}
	b := register("b")
	sb := service(b)
	if _, err = driver.DB().Exec(`UPDATE dynamic_cluster_nodes SET heartbeat=clock_timestamp()-interval '10 minutes' WHERE node_id=$1`, a.ID); err != nil {
		t.Fatal(err)
	}
	if job, e := sb.claimPending(ctx); e != nil || job != nil {
		t.Fatalf("import transferred before fencing: %+v %v", job, e)
	}
	if err = d.Fence(ctx, a.ID, a.Incarnation, "test: old importer stopped"); err != nil {
		t.Fatal(err)
	}
	if r, e := d.Resolve(ctx, "mail:"+u.ID); e != nil || r.NodeID != b.ID {
		t.Fatalf("owner transfer: %+v %v", r, e)
	}
	if job, e := sb.claimPending(ctx); e != nil || job != nil {
		t.Fatalf("active import lease bypassed: %+v %v", job, e)
	}
	if _, err = driver.DB().Exec(`UPDATE migration_jobs SET lease_until=0 WHERE id=$1`, old.ID); err != nil {
		t.Fatal(err)
	}
	recovered, err := sb.claimPending(ctx)
	if err != nil || recovered == nil || recovered.LeaseToken == old.LeaseToken {
		t.Fatalf("recovery claim: %+v %v", recovered, err)
	}
	staleCtx := ctx
	if e := sa.bumpProgress(staleCtx, old, 99, 99, 99, "stale", "{}"); !errors.Is(e, storage.ErrImportLease) {
		t.Fatalf("stale progress accepted: %v", e)
	}
	if e := sa.finishJob(staleCtx, old, StatusDone, ""); !errors.Is(e, storage.ErrImportLease) {
		t.Fatalf("stale completion accepted: %v", e)
	}
	if e := driver.(*storage.Store).CommitIMAPImport(ctx, &storage.Message{MailboxID: local.ID, FilePath: "unused"}, old.ID, old.LeaseToken, "stale"); !errors.Is(e, storage.ErrImportLease) {
		t.Fatalf("stale message accepted: %v", e)
	}
	sb.runJob(ctx, recovered)
	state, err = sb.getJobInternal(ctx, old.ID)
	if err != nil || state.Status != StatusDone || state.Copied != 3 || state.Skipped != 0 {
		t.Fatalf("resumed import: %+v %v", state, err)
	}
	messages, err = driver.ListMessages(ctx, local.ID)
	if err != nil || len(messages) != 2 {
		t.Fatalf("recovery revived deleted mail or duplicated UID: %d %v", len(messages), err)
	}
	for _, m := range messages {
		if m.MessageID == "<import-0@example.net>" {
			t.Fatal("deleted imported message resurrected")
		}
		if _, e := sb.ms.Read(m.FilePath); e != nil {
			t.Fatal(e)
		}
	}
	workspace, err := New(cfg, nil, driver, mailstore.New(cfg.Mailstore.Root))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	createdJobs := make(chan *Job, 16)
	for range 16 {
		wg.Go(func() {
			job, e := sb.CreateJob(ctx, u.ID, CreateRequest{Kind: KindIMAP, Host: host, Port: port, TLS: &tlsOn, Username: "username", Password: "password"})
			if e == nil {
				createdJobs <- job
			} else if !strings.Contains(e.Error(), "active") {
				t.Error(e)
			}
		})
	}
	wg.Wait()
	if len(createdJobs) != 1 {
		t.Fatalf("duplicate active jobs created: %d", len(createdJobs))
	}
	created = <-createdJobs
	if job, e := workspace.claimPending(ctx); e != nil || job != nil {
		t.Fatalf("workspace stole distributed IMAP job: %+v %v", job, e)
	}
	claimed, err := sb.claimPending(ctx)
	if err != nil || claimed == nil {
		t.Fatalf("cancel fixture: %v", err)
	}
	commits := make(chan error, 16)
	for range 16 {
		wg.Go(func() {
			commits <- driver.(*storage.Store).CommitIMAPImport(ctx, nil, claimed.ID, claimed.LeaseToken, "same-skipped-uid")
		})
	}
	wg.Wait()
	accepted := 0
	for range 16 {
		e := <-commits
		if e == nil {
			accepted++
		} else if !errors.Is(e, storage.ErrImportReceipt) {
			t.Fatal(e)
		}
	}
	if accepted != 1 {
		t.Fatalf("duplicate UID committed: %d", accepted)
	}
	progress, e := sb.getJobInternal(ctx, claimed.ID)
	if e != nil || progress.Skipped != 1 {
		t.Fatalf("UID counted repeatedly: %+v %v", progress, e)
	}
	// Hold the source during login. Cancellation must close the connection,
	// rather than leave a blocked import running behind a cancelled DB row.
	blocked, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer blocked.Close()
	requested := make(chan struct{}, 1)
	go func() {
		conn, e := blocked.Accept()
		if e != nil {
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(30 * time.Second))
		fmt.Fprint(conn, "* OK [CAPABILITY IMAP4rev1] waiting\r\n")
		if _, e = bufio.NewReader(conn).ReadString('\n'); e == nil {
			requested <- struct{}{}
			io.Copy(io.Discard, conn)
		}
	}()
	claimed.Host, portText, _ = net.SplitHostPort(blocked.Addr().String())
	claimed.Port, _ = strconv.Atoi(portText)
	runCtx, cancelImport := context.WithCancel(ctx)
	defer cancelImport()
	finished := make(chan struct{})
	go func() { defer close(finished); sb.runJob(runCtx, claimed) }()
	select {
	case <-requested:
	case <-time.After(5 * time.Second):
		t.Fatal("import did not reach blocked source")
	}
	if err = sb.CancelJob(ctx, u.ID, created.ID); err != nil {
		t.Fatal(err)
	}
	if e := sb.renewImportLease(ctx, claimed); !errors.Is(e, storage.ErrImportLease) {
		t.Fatalf("cancelled lease renewed: %v", e)
	}
	select {
	case <-finished:
	case <-time.After(12 * time.Second):
		t.Fatal("cancelled import did not close source connection")
	}
	if e := driver.(*storage.Store).CommitIMAPImport(ctx, nil, claimed.ID, claimed.LeaseToken, "cancelled"); !errors.Is(e, storage.ErrImportLease) {
		t.Fatalf("cancelled job committed: %v", e)
	}
	state, err = sb.getJobInternal(ctx, created.ID)
	if err != nil || state.Status != StatusCancelled {
		t.Fatal("cancellation was overwritten")
	}
}
