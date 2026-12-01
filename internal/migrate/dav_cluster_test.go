package migrate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/davsource"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestClusterDAVImportsResumeAndProtectLocalObjects(t *testing.T) {
	for _, kind := range []string{KindCalDAV, KindCardDAV} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			driver, dsn := postgresfixture.Open(t)
			st := driver.(*storage.Store)
			d := &cluster.Directory{DB: st.DB(), Timeout: time.Minute}
			if err := d.Init(ctx); err != nil {
				t.Fatal(err)
			}
			cfg := config.Default()
			cfg.Storage = config.StorageConfig{Driver: "postgres", Postgres: config.PostgresConfig{DSN: dsn}}
			cfg.Cluster.MailSharding = true
			cfg.Server.SecretsKey = "dav-cluster-key"
			cfg.Mailstore.Root = filepath.Join(t.TempDir(), "mail")
			tenant, err := st.CreateTenant(ctx, "dav")
			if err != nil {
				t.Fatal(err)
			}
			domain, err := st.CreateDomain(ctx, tenant.ID, "example.com")
			if err != nil {
				t.Fatal(err)
			}
			createUser := func(name string) *storage.User {
				t.Helper()
				u, e := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: name + "@example.com", LocalPart: name, Enabled: true})
				if e != nil {
					t.Fatal(e)
				}
				if e = st.EnsureDAVDefaults(ctx, u.ID); e != nil {
					t.Fatal(e)
				}
				return u
			}
			u := createUser("owner")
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
				s, e := New(cfg, nil, st, mailstore.New(cfg.Mailstore.Root))
				if e != nil {
					t.Fatal(e)
				}
				if e = s.SetClusterImports(n, cluster.WriterGate{Directory: d, Node: n, Resolve: func(ctx context.Context, id string) (cluster.Route, error) { return d.Resolve(ctx, "mail:"+id) }}); e != nil {
					t.Fatal(e)
				}
				return s
			}
			a := register("a")
			sa := service(a)
			if _, err = d.Resolve(ctx, "mail:"+u.ID); err != nil {
				t.Fatal(err)
			}
			source := davsource.New(t, kind)
			defer source.Close()
			url := source.URL + "/"
			if kind == KindCalDAV {
				url = source.URL + "/calendar/"
			}
			req := CreateRequest{Kind: kind, URL: url, Username: "source-user", Password: "source-secret"}
			created, err := sa.CreateJob(ctx, u.ID, req)
			if err != nil {
				t.Fatal(err)
			}
			old, err := sa.claimPending(ctx)
			if err != nil || old == nil || old.ID != created.ID {
				t.Fatalf("claim: %+v %v", old, err)
			}
			cal, _ := st.GetCalendarByName(ctx, u.ID, "default")
			book, _ := st.GetAddressBookByName(ctx, u.ID, "default")
			commit := func(s *Service, j *Job, uid, href string, foreign bool) (bool, error) {
				if kind == KindCalDAV {
					data := strings.ReplaceAll(davsource.Event, "event-one", uid)
					id := cal.ID
					if foreign {
						id = "foreign-calendar"
					}
					return s.importCalendar(ctx, j, &storage.CalendarObject{CalendarID: id, UID: uid, HrefName: href, Data: data, Component: "VEVENT"})
				}
				data := strings.ReplaceAll(davsource.ContactOne, "contact-one", uid)
				id := book.ID
				if foreign {
					id = "foreign-book"
				}
				return s.importContact(ctx, j, &storage.AddressObject{AddressBookID: id, UID: uid, HrefName: href, Data: data})
			}
			first, second, href := "event-one", "task-two", "task.ics"
			if kind == KindCardDAV {
				first, second, href = "contact-one", "contact-two", "two.vcf"
			}
			if copied, e := commit(sa, old, first, "first", false); e != nil || !copied {
				t.Fatalf("first import: %v %v", copied, e)
			}
			if kind == KindCalDAV {
				err = st.DeleteCalendarObject(ctx, cal.ID, "first")
			} else {
				err = st.DeleteAddressObject(ctx, book.ID, "first")
			}
			if err != nil {
				t.Fatal(err)
			}
			b := register("b")
			sb := service(b)
			if _, err = st.DB().Exec(`UPDATE dynamic_cluster_nodes SET heartbeat=clock_timestamp()-interval '10 minutes' WHERE node_id=$1`, a.ID); err != nil {
				t.Fatal(err)
			}
			if job, e := sb.claimPending(ctx); e != nil || job != nil {
				t.Fatalf("DAV import transferred before fencing: %+v %v", job, e)
			}
			if err = d.Fence(ctx, a.ID, a.Incarnation, "test: old DAV importer stopped"); err != nil {
				t.Fatal(err)
			}
			if r, e := d.Resolve(ctx, "mail:"+u.ID); e != nil || r.NodeID != b.ID {
				t.Fatalf("owner transfer: %+v %v", r, e)
			}
			if job, e := sb.claimPending(ctx); e != nil || job != nil {
				t.Fatalf("active DAV lease bypassed: %+v %v", job, e)
			}
			if _, err = st.DB().Exec(`UPDATE migration_jobs SET lease_until=0 WHERE id=$1`, old.ID); err != nil {
				t.Fatal(err)
			}
			recovered, err := sb.claimPending(ctx)
			if err != nil || recovered == nil {
				t.Fatalf("recovery claim: %v", err)
			}
			if _, e := commit(sa, old, "stale", "stale", false); !errors.Is(e, storage.ErrImportLease) {
				t.Fatalf("stale DAV write accepted: %v", e)
			}
			if e := sa.finishJob(ctx, old, StatusDone, ""); !errors.Is(e, storage.ErrImportLease) {
				t.Fatalf("stale DAV finish accepted: %v", e)
			}
			sb.runJob(ctx, recovered)
			state, err := sb.getJobInternal(ctx, old.ID)
			if err != nil || state.Status != StatusDone || state.Copied != 2 || state.Skipped != 0 || state.Errors != 0 {
				t.Fatalf("DAV recovery result: %+v %v", state, err)
			}
			if kind == KindCalDAV {
				objects, e := st.ListCalendarObjects(ctx, cal.ID)
				if e != nil || len(objects) != 1 || objects[0].UID != second {
					t.Fatalf("calendar resurrected deleted UID: %+v %v", objects, e)
				}
			} else {
				objects, e := st.ListAddressObjects(ctx, book.ID)
				if e != nil || len(objects) != 1 || objects[0].UID != second {
					t.Fatalf("contacts resurrected deleted UID: %+v %v", objects, e)
				}
			}
			if _, err = sb.CreateJob(ctx, u.ID, req); err != nil {
				t.Fatal(err)
			}
			next, err := sb.claimPending(ctx)
			if err != nil || next == nil {
				t.Fatalf("next claim: %v", err)
			}
			locked, e := st.DB().BeginTx(ctx, nil)
			if e != nil {
				t.Fatal(e)
			}
			var lockedID string
			if e = locked.QueryRow(`SELECT id FROM migration_jobs WHERE id=$1 FOR UPDATE`, next.ID).Scan(&lockedID); e != nil {
				locked.Rollback()
				t.Fatal(e)
			}
			deadline, cancelRenew := context.WithTimeout(ctx, time.Second)
			renewErr := sb.renewImportLease(deadline, next)
			cancelRenew()
			locked.Rollback()
			if renewErr != nil {
				t.Fatalf("object transaction blocked heartbeat or cancelled valid lease: %v", renewErr)
			}
			if _, e := commit(sb, next, "collision", href, false); !errors.Is(e, storage.ErrImportHref) {
				t.Fatalf("existing href overwritten: %v", e)
			}
			if copied, e := commit(sb, next, second, "alias", false); e != nil || copied {
				t.Fatalf("existing UID overwritten: %v %v", copied, e)
			}
			if _, e := commit(sb, next, second, "alias", false); !errors.Is(e, storage.ErrImportReceipt) {
				t.Fatalf("duplicate skip recorded: %v", e)
			}
			foreign := createUser("foreign")
			foreignCal, _ := st.CreateCalendar(ctx, &storage.Calendar{ID: "foreign-calendar", UserID: foreign.ID, Name: "target", DisplayName: "target"})
			foreignBook, _ := st.CreateAddressBook(ctx, &storage.AddressBook{ID: "foreign-book", UserID: foreign.ID, Name: "target", DisplayName: "target"})
			if foreignCal == nil || foreignBook == nil {
				t.Fatal("foreign destinations missing")
			}
			if _, e := commit(sb, next, "foreign", "foreign", true); !errors.Is(e, storage.ErrImportLease) {
				t.Fatalf("foreign destination accepted: %v", e)
			}
			var wg sync.WaitGroup
			results := make(chan error, 16)
			for range 16 {
				wg.Go(func() { _, e := commit(sb, next, "concurrent", "concurrent", false); results <- e })
			}
			wg.Wait()
			accepted := 0
			for range 16 {
				e := <-results
				if e == nil {
					accepted++
				} else if !errors.Is(e, storage.ErrImportReceipt) {
					t.Fatal(e)
				}
			}
			if accepted != 1 {
				t.Fatalf("concurrent DAV UID committed %d times", accepted)
			}
			progress, e := sb.getJobInternal(ctx, next.ID)
			if e != nil || progress.Copied != 1 || progress.Skipped != 1 {
				t.Fatalf("DAV counters not atomic: %+v %v", progress, e)
			}
			if _, err = st.DB().Exec(`UPDATE migration_jobs SET lease_until=0 WHERE id=$1`, next.ID); err != nil {
				t.Fatal(err)
			}
			if _, e = commit(sb, next, "expired", "expired", false); !errors.Is(e, storage.ErrImportLease) {
				t.Fatalf("expired DAV lease accepted: %v", e)
			}
			workspace, e := New(cfg, nil, st, mailstore.New(cfg.Mailstore.Root))
			if e != nil {
				t.Fatal(e)
			}
			if j, e := workspace.claimPending(ctx); e != nil || j != nil {
				t.Fatalf("workspace claimed distributed DAV job: %+v %v", j, e)
			}
			if kind == KindCardDAV {
				active, e := sb.claimPending(ctx)
				if e != nil || active == nil {
					t.Fatalf("cancel claim: %v", e)
				}
				started := make(chan struct{}, 1)
				blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					io.Copy(io.Discard, r.Body)
					started <- struct{}{}
					<-r.Context().Done()
				}))
				defer blocked.Close()
				defer blocked.CloseClientConnections()
				active.URL = blocked.URL
				runCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				done := make(chan struct{})
				go func() { defer close(done); sb.runJob(runCtx, active) }()
				select {
				case <-started:
				case <-time.After(5 * time.Second):
					t.Fatal("DAV request did not start")
				}
				if e = sb.CancelJob(ctx, u.ID, active.ID); e != nil {
					t.Fatal(e)
				}
				select {
				case <-done:
				case <-time.After(12 * time.Second):
					t.Fatal("cancelled DAV request stayed open")
				}
				if state, e := sb.getJobInternal(ctx, active.ID); e != nil || state.Status != StatusCancelled {
					t.Fatal(fmt.Sprintf("DAV cancellation overwritten: %+v %v", state, e))
				}
			}
		})
	}
}
