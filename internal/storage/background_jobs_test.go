package storage_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
	"github.com/tayga/tms/internal/travel"
)

type backgroundFixture struct {
	st    storage.Driver
	dir   *cluster.Directory
	a, b  storage.BackgroundOwner
	users [2]*storage.User
	boxes [2]*storage.Mailbox
}

func newBackgroundFixture(t *testing.T) backgroundFixture {
	t.Helper()
	ctx := context.Background()
	st, _ := postgresfixture.Open(t)
	f := backgroundFixture{st: st, dir: &cluster.Directory{DB: st.DB(), Timeout: time.Hour}}
	if err := f.dir.Init(ctx); err != nil {
		t.Fatal(err)
	}
	org, err := st.CreateTenant(ctx, "jobs")
	if err != nil {
		t.Fatal(err)
	}
	dom, err := st.CreateDomain(ctx, org.ID, "jobs.test")
	if err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"a", "b"} {
		n := cluster.Node{ID: name, Incarnation: uuid.NewString(), URL: "https://" + name + ":8443", Capacity: 1}
		if err = f.dir.Register(ctx, n); err != nil {
			t.Fatal(err)
		}
		user, e := st.CreateUser(ctx, &storage.User{TenantID: org.ID, DomainID: dom.ID, Email: name + "@jobs.test", LocalPart: name, Enabled: true})
		if e != nil {
			t.Fatal(e)
		}
		f.users[i] = user
		r, e := f.dir.Resolve(ctx, "mail:"+user.ID)
		if e != nil || r.NodeID != name {
			t.Fatalf("fixture ownership: %+v %v", r, e)
		}
		owner := storage.BackgroundOwner{NodeID: name, Incarnation: n.Incarnation, Timeout: time.Hour}
		if i == 0 {
			f.a = owner
		} else {
			f.b = owner
		}
		box, e := st.EnsureMailbox(ctx, user.ID, "INBOX", "/unused")
		if e != nil {
			t.Fatal(e)
		}
		f.boxes[i] = box
	}
	return f
}
func (f backgroundFixture) calendarJob(t *testing.T, who int, created int64) string {
	t.Helper()
	id := storage.NewID()
	_, err := f.st.DB().Exec(`INSERT INTO calendar_deliveries(id,sender,recipient,recipient_user_id,subject,data,next_attempt,created_at) VALUES($1,$2,$3,$4,'Invitation',$5,0,$6)`, id, f.users[1-who].Email, f.users[who].Email, f.users[who].ID, []byte("Subject: Invitation\r\n\r\nimmutable"), created)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
func (f backgroundFixture) travelMessage(t *testing.T, who int) *storage.Message {
	t.Helper()
	ctx := context.Background()
	if err := f.st.SetTravelMode(ctx, f.users[who].ID, "auto"); err != nil {
		t.Fatal(err)
	}
	msg, err := f.st.InsertMessage(ctx, &storage.Message{MailboxID: f.boxes[who].ID, FilePath: "unused", Size: 100})
	if err != nil {
		t.Fatal(err)
	}
	return msg
}
func backgroundTicket() *travel.Ticket {
	return travel.Parse("Flight:SU1234\nFrom:Moscow\nTo:Delhi\nDeparture:2027-10-25 23:30 UTC+3\nArrival:2027-10-26 07:00 +05:30\nPassenger:TEST PERSON\nBooking:TEST123\nSeat:12A")
}

func TestBackgroundQueuesExcludeForeignBacklogs(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := context.Background()
	for range 105 {
		f.calendarJob(t, 0, 0)
		f.travelMessage(t, 0)
	}
	own := f.calendarJob(t, 1, time.Now().UnixNano())
	message := f.travelMessage(t, 1)
	deliveries, err := f.st.PendingCalendarDeliveriesForNode(ctx, f.b)
	if err != nil || len(deliveries) != 1 || deliveries[0].ID != own {
		t.Fatalf("calendar backlog starved owner: %d %v", len(deliveries), err)
	}
	jobs, err := f.st.PendingTravelJobsForNode(ctx, f.b)
	if err != nil || len(jobs) != 1 || jobs[0].MessageID != message.ID {
		t.Fatalf("travel backlog starved owner: %d %v", len(jobs), err)
	}
	foreign := f.calendarJob(t, 0, 1)
	if _, err = f.st.ClaimCalendarDeliveryByID(ctx, foreign, &f.b); !errors.Is(err, storage.ErrJobLease) {
		t.Fatalf("foreign calendar claim allowed: %v", err)
	}
}

func TestTravelLeaseFencesCandidatesAndAutomaticCalendarWrites(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := context.Background()
	msg := f.travelMessage(t, 0)
	other := f.travelMessage(t, 1)
	old, err := f.st.ClaimTravelJobByID(ctx, msg.ID, &f.a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.st.RecordTravelCandidates(storage.WithTravelJob(ctx, old), f.users[1].ID, other.ID, []*travel.Ticket{backgroundTicket()}); !errors.Is(err, storage.ErrJobLease) {
		t.Fatalf("foreign source accepted: %v", err)
	}
	if err = f.dir.Fence(ctx, f.a.NodeID, f.a.Incarnation, "test-only old worker stopped"); err != nil {
		t.Fatal(err)
	}
	if _, err = f.dir.Resolve(ctx, "mail:"+f.users[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.st.DB().Exec(`UPDATE travel_jobs SET lease_until=0 WHERE message_id=$1`, msg.ID); err != nil {
		t.Fatal(err)
	}
	fresh, err := f.st.ClaimTravelJobByID(ctx, msg.ID, &f.b)
	if err != nil || fresh.Token == old.Token {
		t.Fatalf("new claim: %+v %v", fresh, err)
	}
	if _, err = f.st.RecordTravelCandidates(storage.WithTravelJob(ctx, old), f.users[0].ID, msg.ID, []*travel.Ticket{backgroundTicket()}); !errors.Is(err, storage.ErrJobLease) {
		t.Fatalf("late candidates accepted: %v", err)
	}
	if err = f.st.FinishTravelJob(ctx, old, "late", false); !errors.Is(err, storage.ErrJobLease) {
		t.Fatalf("late completion accepted: %v", err)
	}
	scoped := storage.WithTravelJob(ctx, fresh)
	items, err := f.st.RecordTravelCandidates(scoped, f.users[0].ID, msg.ID, []*travel.Ticket{backgroundTicket()})
	if err != nil || len(items) != 1 {
		t.Fatalf("new candidates: %+v %v", items, err)
	}
	start, end, _ := items[0].Ticket.Times()
	if _, err = f.st.SaveTravelEvent(storage.WithTravelJob(ctx, old), f.users[0].ID, items[0].ID, start, end, "", true); !errors.Is(err, storage.ErrJobLease) {
		t.Fatalf("late auto save accepted: %v", err)
	}
	event, err := f.st.SaveTravelEvent(scoped, f.users[0].ID, items[0].ID, start, end, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.st.DeleteCalendarObject(ctx, event.CalendarID, event.HrefName); err != nil {
		t.Fatal(err)
	}
	if _, err = f.st.SaveTravelEvent(scoped, f.users[0].ID, items[0].ID, start, end, "", true); !errors.Is(err, storage.ErrCalendarConflict) {
		t.Fatalf("deleted event resurrected: %v", err)
	}
	if err = f.st.FinishTravelJob(ctx, fresh, "", false); err != nil {
		t.Fatal(err)
	}
}

func TestCalendarLeaseRejectsIOBeforeReceiptAndRetainsDeletedMail(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := context.Background()
	id := f.calendarJob(t, 0, 0)
	old, err := f.st.ClaimCalendarDeliveryByID(ctx, id, &f.a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.st.DB().Exec(`UPDATE calendar_deliveries SET lease_until=0 WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	var expiredCalls atomic.Int32
	if err = f.st.CommitLocalCalendarDelivery(ctx, old, func() (*storage.Message, error) { expiredCalls.Add(1); return nil, nil }); !errors.Is(err, storage.ErrCalendarConflict) || expiredCalls.Load() != 0 {
		t.Fatalf("expired current lease performed IO: %d %v", expiredCalls.Load(), err)
	}
	fresh, err := f.st.ClaimCalendarDeliveryByID(ctx, id, &f.a)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	build := func() (*storage.Message, error) {
		calls.Add(1)
		return &storage.Message{MailboxID: f.boxes[0].ID, FilePath: "immutable-message", Size: 10}, nil
	}
	if err = f.st.CommitLocalCalendarDelivery(ctx, old, build); !errors.Is(err, storage.ErrCalendarConflict) || calls.Load() != 0 {
		t.Fatalf("stale file IO: %d %v", calls.Load(), err)
	}
	if err = f.st.RetryCalendarDelivery(ctx, old, "late"); !errors.Is(err, storage.ErrJobLease) {
		t.Fatalf("stale retry accepted: %v", err)
	}
	if err = f.st.CommitLocalCalendarDelivery(ctx, fresh, build); err != nil {
		t.Fatal(err)
	}
	if err = f.st.DeleteMessage(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err = f.st.CommitLocalCalendarDelivery(ctx, fresh, build); !errors.Is(err, storage.ErrCalendarConflict) || calls.Load() != 1 {
		t.Fatalf("receipt repeated file IO: %d %v", calls.Load(), err)
	}
	if err = f.st.CompleteCalendarDelivery(ctx, fresh); err != nil {
		t.Fatal(err)
	}
}

type backgroundFencer struct{ called *atomic.Bool }

func (f backgroundFencer) Fence(ctx context.Context, r cluster.FenceRequest) (cluster.FenceProof, error) {
	f.called.Store(true)
	return cluster.FenceProof{Attempt: r.Attempt, NodeID: r.Node.ID, Incarnation: r.Node.Incarnation, PoweredOff: true, Evidence: "simulated infrastructure power-off"}, nil
}

func TestBackgroundTransactionDoesNotBlockHeartbeatOrInfrastructureFencing(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := context.Background()
	id := f.calendarJob(t, 0, 0)
	job, err := f.st.ClaimCalendarDeliveryByID(ctx, id, &f.a)
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- f.st.CommitLocalCalendarDelivery(ctx, job, func() (*storage.Message, error) {
			close(entered)
			<-release
			return &storage.Message{MailboxID: f.boxes[0].ID, FilePath: "blocked"}, nil
		})
	}()
	<-entered
	released := false
	defer func() {
		if !released {
			close(release)
			<-done
		}
	}()
	deadline, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err = f.dir.Heartbeat(deadline, f.a.NodeID, f.a.Incarnation); err != nil {
		t.Fatalf("job blocked heartbeat: %v", err)
	}
	if _, err = f.st.DB().Exec(`UPDATE dynamic_cluster_nodes SET heartbeat=clock_timestamp()-interval '2 hours' WHERE node_id=$1`, f.a.NodeID); err != nil {
		t.Fatal(err)
	}
	var called atomic.Bool
	if err = f.dir.Recover(deadline, f.a.NodeID, f.a.Incarnation, backgroundFencer{&called}); err != nil || !called.Load() {
		t.Fatalf("blocked infrastructure fencer: %v", err)
	}
	close(release)
	released = true
	if err = <-done; !errors.Is(err, storage.ErrJobLease) {
		t.Fatalf("fenced callback committed: %v", err)
	}
}

func TestCurrentTravelLeaseExpiryAndCandidateScope(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := context.Background()
	source := f.travelMessage(t, 0)
	other := f.travelMessage(t, 0)
	job, err := f.st.ClaimTravelJobByID(ctx, source.ID, &f.a)
	if err != nil {
		t.Fatal(err)
	}
	scoped := storage.WithTravelJob(ctx, job)
	items, err := f.st.RecordTravelCandidates(scoped, f.users[0].ID, source.ID, []*travel.Ticket{backgroundTicket()})
	if err != nil {
		t.Fatal(err)
	}
	otherTicket := *backgroundTicket()
	otherTicket.Number = "SU9999"
	unrelated, err := f.st.RecordTravelCandidates(ctx, f.users[0].ID, other.ID, []*travel.Ticket{&otherTicket})
	if err != nil {
		t.Fatal(err)
	}
	start, end, _ := unrelated[0].Ticket.Times()
	if _, err = f.st.SaveTravelEvent(scoped, f.users[0].ID, unrelated[0].ID, start, end, "", true); !errors.Is(err, storage.ErrJobLease) {
		t.Fatalf("job saved an unrelated candidate: %v", err)
	}
	if _, err = f.st.DB().Exec(`UPDATE travel_jobs SET lease_until=0 WHERE message_id=$1`, source.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.st.RecordTravelCandidates(scoped, f.users[0].ID, source.ID, []*travel.Ticket{&otherTicket}); !errors.Is(err, storage.ErrJobLease) {
		t.Fatalf("expired current token recorded candidates: %v", err)
	}
	start, end, _ = items[0].Ticket.Times()
	if _, err = f.st.SaveTravelEvent(scoped, f.users[0].ID, items[0].ID, start, end, "", true); !errors.Is(err, storage.ErrJobLease) {
		t.Fatalf("expired current token saved an event: %v", err)
	}
	if err = f.st.FinishTravelJob(ctx, job, "expired", false); !errors.Is(err, storage.ErrJobLease) {
		t.Fatalf("expired current token completed: %v", err)
	}
}

func TestBackgroundConcurrentClaimsReturnOneWinner(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := context.Background()
	id := f.calendarJob(t, 0, 0)
	msg := f.travelMessage(t, 0)
	for _, kind := range []string{"calendar", "travel"} {
		t.Run(kind, func(t *testing.T) {
			results := make(chan error, 16)
			var count atomic.Int32
			for range 16 {
				go func() {
					var err error
					if kind == "calendar" {
						var job *storage.CalendarDelivery
						job, err = f.st.ClaimCalendarDeliveryByID(ctx, id, &f.a)
						if err == nil && job.Attempts != 1 {
							t.Errorf("unexpected attempts: %d", job.Attempts)
						}
					} else {
						var job *storage.TravelJob
						job, err = f.st.ClaimTravelJobByID(ctx, msg.ID, &f.a)
						if err == nil && job.Attempts != 1 {
							t.Errorf("unexpected attempts: %d", job.Attempts)
						}
					}
					if err == nil {
						count.Add(1)
					}
					results <- err
				}()
			}
			for range 16 {
				if err := <-results; err != nil && !errors.Is(err, storage.ErrNotFound) {
					t.Fatal(err)
				}
			}
			if count.Load() != 1 {
				t.Fatalf("%s claims: %d", kind, count.Load())
			}
		})
	}
}

func TestExternalCalendarHandoffIsIndependentOfMailboxOwner(t *testing.T) {
	f := newBackgroundFixture(t)
	ctx := context.Background()
	id := storage.NewID()
	if _, err := f.st.DB().Exec(`INSERT INTO calendar_deliveries(id,sender,recipient,recipient_user_id,subject,data,next_attempt,created_at) VALUES($1,$2,'external@outside.invalid','','External',$3,0,0)`, id, f.users[0].Email, []byte("Subject: External\r\n\r\nimmutable")); err != nil {
		t.Fatal(err)
	}
	if err := f.dir.Fence(ctx, f.a.NodeID, f.a.Incarnation, "test-only prior sender owner stopped"); err != nil {
		t.Fatal(err)
	}
	job, err := f.st.ClaimCalendarDeliveryByID(ctx, id, &f.b)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.st.CommitCalendarDelivery(ctx, job, nil); err != nil {
		t.Fatal(err)
	}
	if err = f.st.CompleteCalendarDelivery(ctx, job); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = f.st.DB().QueryRow(`SELECT count(*) FROM outbound_queue WHERE id=$1`, id).Scan(&count); err != nil || count != 1 {
		t.Fatalf("SMTP handoff receipt: %d %v", count, err)
	}
}
