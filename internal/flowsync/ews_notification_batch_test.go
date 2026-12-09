package flowsync

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/storage"
)

// Keep other optional reads identical; hide only attachment batching.
type notificationIndividualStore struct{ storage.Driver }

func (s notificationIndividualStore) CountMailboxMessages(ctx context.Context, ids []string) (map[string]storage.MailboxMessageCounts, error) {
	return s.Driver.(storage.MailboxCountsReader).CountMailboxMessages(ctx, ids)
}
func (s notificationIndividualStore) CountTasks(ctx context.Context, user string) (int, error) {
	return s.Driver.(storage.TaskCountReader).CountTasks(ctx, user)
}

type notificationBatchSpy struct {
	notificationIndividualStore
	batches, individual int
	fail                error
}

func (s *notificationBatchSpy) ReadCalendarAttachmentBatch(ctx context.Context, user string, ids []string, files bool) (map[string]storage.CalendarAttachmentBatch, error) {
	s.batches++
	if s.fail != nil {
		return nil, s.fail
	}
	return s.Driver.(storage.CalendarAttachmentBatchReader).ReadCalendarAttachmentBatch(ctx, user, ids, files)
}
func (s *notificationBatchSpy) ListCalendarEventAttachments(ctx context.Context, id string) ([]*storage.CalendarAttachment, error) {
	s.individual++
	return s.Driver.ListCalendarEventAttachments(ctx, id)
}

func TestEWSNotificationBatchMatchesIndividual(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			ctx, eas, u, cal, _ := calendarSnapshotBenchFixture(t, driver, 503)
			st := eas.store
			objects, err := st.ListCalendarObjects(ctx, cal)
			if err != nil {
				t.Fatal(err)
			}
			for _, idx := range []int{0, 500, 502} {
				for _, name := range []string{"a.txt", "z.txt"} {
					_, err = st.CreateCalendarAttachment(ctx, &storage.CalendarAttachment{CalendarObjectID: objects[idx].ID, UserID: u.ID, Filename: name, ContentType: "text/plain", Size: 12, StoragePath: "not-read", EWSItemXML: strings.Repeat("large", 1024)})
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			spy := &notificationBatchSpy{notificationIndividualStore: notificationIndividualStore{st}}
			fast := &ewsHandler{store: spy, ms: eas.ms}
			previous := &ewsHandler{store: notificationIndividualStore{st}, ms: eas.ms}
			sub := &ewsSubscription{Folders: map[string]bool{cal: true}}
			check := func() {
				t.Helper()
				want, e := previous.notificationSnapshot(ctx, u, sub)
				if e != nil {
					t.Fatal(e)
				}
				got, e := fast.notificationSnapshot(ctx, u, sub)
				if e != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("notification changed: %v", e)
				}
			}
			check()
			if spy.batches != 1 || spy.individual != 0 {
				t.Fatal("per-event reads remain", spy.batches, spy.individual)
			}
			files, err := st.ListCalendarAttachments(ctx, objects[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			before, err := fast.notificationSnapshot(ctx, u, sub)
			if err != nil {
				t.Fatal(err)
			}
			query := `UPDATE calendar_attachments SET content_type=? WHERE id=?`
			if driver == "postgres" {
				query = `UPDATE calendar_attachments SET content_type=$1 WHERE id=$2`
			}
			if _, err = st.DB().ExecContext(ctx, query, "application/json", files[0].ID); err != nil {
				t.Fatal(err)
			}
			check()
			after, err := fast.notificationSnapshot(ctx, u, sub)
			if err != nil || before[objects[0].ID].Hash == after[objects[0].ID].Hash {
				t.Fatal("ContentType-only update lost", err)
			}
			if err = st.DeleteCalendarAttachment(ctx, files[0].ID); err != nil {
				t.Fatal(err)
			}
			check()
			spy.fail = errors.New("batch unavailable")
			if _, err = fast.notificationSnapshot(ctx, u, sub); !errors.Is(err, spy.fail) {
				t.Fatal("batch error lost", err)
			}
		})
	}
}

func TestEWSNotificationBatchInvitationFallback(t *testing.T) {
	f := newMeetingFixture(t)
	spy := &notificationBatchSpy{notificationIndividualStore: notificationIndividualStore{f.st}}
	fast := &ewsHandler{store: spy, ms: f.h.ms}
	previous := &ewsHandler{store: notificationIndividualStore{f.st}, ms: f.h.ms}
	sub := &ewsSubscription{All: true}
	for _, user := range []*storage.User{f.owner, f.guest} {
		want, e := previous.notificationSnapshot(f.ctx, user, sub)
		if e != nil {
			t.Fatal(e)
		}
		got, e := fast.notificationSnapshot(f.ctx, user, sub)
		if e != nil || !reflect.DeepEqual(got, want) {
			t.Fatal("invitation snapshot changed", e)
		}
	}
	if spy.individual == 0 {
		t.Fatal("invitation bypassed individual checks")
	}
}

func TestEWSNotificationBatchSharedCalendarPrivacy(t *testing.T) {
	ctx, st, owner, eas, _, _ := syncFixture(t)
	cal, err := st.GetCalendarByName(ctx, owner.ID, "default")
	if err != nil {
		t.Fatal(err)
	}
	viewer := standardMeetingPeer(t, ctx, st, owner, "notify-viewer")
	if err = st.SetCalendarACL(ctx, cal.ID, viewer.ID, "read"); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i, private := range []bool{false, true} {
		uid := fmt.Sprintf("notify-shared-%d", i)
		extra := ""
		if private {
			extra = "CLASS:PRIVATE\r\n"
		}
		o, e := st.UpsertCalendarObject(ctx, &storage.CalendarObject{CalendarID: cal.ID, UID: uid, HrefName: uid + ".ics", Component: "VEVENT", Data: "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:" + uid + "\r\nDTSTART:20261210T100000Z\r\n" + extra + "END:VEVENT\r\nEND:VCALENDAR\r\n"})
		if e != nil {
			t.Fatal(e)
		}
		ids = append(ids, o.ID)
	}
	spy := &notificationBatchSpy{notificationIndividualStore: notificationIndividualStore{st}}
	fast := &ewsHandler{store: spy, ms: eas.ms}
	previous := &ewsHandler{store: notificationIndividualStore{st}, ms: eas.ms}
	sub := &ewsSubscription{Folders: map[string]bool{cal.ID: true}}
	want, e := previous.notificationSnapshot(ctx, viewer, sub)
	if e != nil {
		t.Fatal(e)
	}
	got, e := fast.notificationSnapshot(ctx, viewer, sub)
	if e != nil || !reflect.DeepEqual(got, want) {
		t.Fatal("shared snapshot changed", e)
	}
	if _, ok := got[ids[0]]; !ok {
		t.Fatal("public event missing")
	}
	if _, ok := got[ids[1]]; ok {
		t.Fatal("private event exposed")
	}
	if spy.individual != 1 {
		t.Fatal("shared access bypassed", spy.individual)
	}
	if e = st.DeleteCalendarACL(ctx, cal.ID, viewer.ID); e != nil {
		t.Fatal(e)
	}
	got, e = fast.notificationSnapshot(ctx, viewer, sub)
	if e != nil {
		t.Fatal(e)
	}
	if _, ok := got[ids[0]]; ok {
		t.Fatal("revoked event exposed")
	}
}

func BenchmarkEWSNotificationAttachmentBatch(b *testing.B) {
	for _, driver := range []string{"sqlite", "postgres"} {
		for _, count := range []int{1, 1000} {
			b.Run(fmt.Sprintf("%s/%d", driver, count), func(b *testing.B) {
				ctx, eas, u, cal, _ := calendarSnapshotBenchFixture(b, driver, count)
				objects, e := eas.store.ListCalendarObjects(ctx, cal)
				if e != nil {
					b.Fatal(e)
				}
				for i, o := range objects {
					if i%10 == 0 {
						_, e = eas.store.CreateCalendarAttachment(ctx, &storage.CalendarAttachment{CalendarObjectID: o.ID, UserID: u.ID, Filename: "plan.txt", ContentType: "text/plain", Size: 1024, StoragePath: "not-read", EWSItemXML: strings.Repeat("x", 4096)})
						if e != nil {
							b.Fatal(e)
						}
					}
				}
				sub := &ewsSubscription{Folders: map[string]bool{cal: true}}
				previous := &ewsHandler{store: notificationIndividualStore{eas.store}, ms: eas.ms}
				want, e := previous.notificationSnapshot(ctx, u, sub)
				if e != nil {
					b.Fatal(e)
				}
				for _, mode := range []string{"individual", "batch"} {
					b.Run(mode, func(b *testing.B) {
						h := &ewsHandler{store: eas.store, ms: eas.ms}
						if mode == "individual" {
							h = previous
						}
						got, e := h.notificationSnapshot(ctx, u, sub)
						if e != nil || !reflect.DeepEqual(got, want) {
							b.Fatal("snapshot differs", e)
						}
						b.ReportAllocs()
						b.ResetTimer()
						for i := 0; i < b.N; i++ {
							if _, e = h.notificationSnapshot(ctx, u, sub); e != nil {
								b.Fatal(e)
							}
						}
					})
				}
			})
		}
	}
}
