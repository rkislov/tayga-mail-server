package flowsync

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/calutil"
	"github.com/tayga/tms/internal/storage"
)

// Previous projection is a wire-level oracle independent of the new parser reuse.
func (h *easHandler) legacyVisitCalendarObjects(ctx context.Context, u *storage.User, objs []*storage.CalendarObject, visit func(calendarAdd) error) error {
	cutoff := filterCutoff(contextPreferences(ctx).Filter, time.Now().UTC())
	for _, o := range objs {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Retain the RSVP record for safe retries/reacceptance, but expose a
		// deletion to ActiveSync as required for a declined meeting.
		if calutil.DeclinedBy(o.Data, u.Email) && !isRecurringCalendar(o.Data) {
			continue
		}
		if !cutoff.IsZero() && o.DTEnd != nil && o.DTEnd.Before(cutoff) && !strings.Contains(strings.ToUpper(o.Data), "RRULE:") {
			continue
		}
		ev := parseICalEvent(o.Data)
		start, end := formatASTime(o.DTStart), formatASTime(o.DTEnd)
		if start == "" {
			start = ev.Start
		}
		if end == "" {
			end = ev.End
		}
		subject := ev.Summary
		if subject == "" {
			subject = o.UID
		}
		links, err := h.store.CalendarAttachmentLinks(ctx, o.ID, u.ID)
		if err != nil {
			return err
		}
		attachments, err := h.calendarAttachmentsXML(ctx, o.ID, links...)
		if err != nil {
			return err
		}
		recurrence, err := calendarRecurrenceXML(ctx, o.Data, u.Email)
		if err != nil {
			return err
		}
		if err := visit(calendarAdd{
			ServerID:       o.ID, // calendar object UUID
			Subject:        subject,
			Location:       ev.Location,
			LocationXML:    calendarLocationXML(ctx, o.Data),
			StartTime:      start,
			EndTime:        end,
			UID:            o.UID,
			AllDay:         ev.AllDay,
			MeetingXML:     calendarMeetingXML(o.Data, u.Email) + recurrence,
			AttachmentsXML: attachments,
			Body:           calendarDownloadDescription(ev.Description, links),
		}); err != nil {
			return err
		}
	}
	return nil
}

type calendarIndividualStore struct{ storage.Driver }

type calendarBatchSpy struct {
	storage.Driver
	reader                storage.CalendarAttachmentBatchReader
	batches, links, files int
}

func (s *calendarBatchSpy) ReadCalendarAttachmentBatch(ctx context.Context, user string, ids []string, files bool) (map[string]storage.CalendarAttachmentBatch, error) {
	s.batches++
	return s.reader.ReadCalendarAttachmentBatch(ctx, user, ids, files)
}
func (s *calendarBatchSpy) CalendarAttachmentLinks(ctx context.Context, id, user string) ([]storage.CalendarAttachmentLink, error) {
	s.links++
	return s.Driver.CalendarAttachmentLinks(ctx, id, user)
}
func (s *calendarBatchSpy) ListCalendarEventAttachments(ctx context.Context, id string) ([]*storage.CalendarAttachment, error) {
	s.files++
	return s.Driver.ListCalendarEventAttachments(ctx, id)
}

func TestCalendarProjectionBatchMatchesPreviousWire(t *testing.T) {
	f := newMeetingFixture(t)
	st := f.st.(*storage.Store)
	for i, data := range []string{
		"BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:geo\r\nSUMMARY:Unicode Ж & <plan>\r\nLOCATION:Room\r\nGEO:55.75;37.62\r\nDTSTART;VALUE=DATE:20261210\r\nDTEND;VALUE=DATE:20261211\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n",
		"BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:minimal\r\nSUMMARY:Folded text\r\nDESCRIPTION:First line\r\n continued\r\nDTSTART:20261210T100000Z\r\nDTEND:20261210T110000Z\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n",
	} {
		uid := []string{"geo", "minimal"}[i]
		if _, e := st.UpsertCalendarObject(f.ctx, &storage.CalendarObject{CalendarID: f.original.CalendarID, UID: uid, HrefName: uid + ".ics", Component: "VEVENT", Data: data}); e != nil {
			t.Fatal(e)
		}
	}
	for _, id := range []string{f.original.ID, f.received.ID} {
		if _, e := st.CreateCalendarAttachment(f.ctx, &storage.CalendarAttachment{CalendarObjectID: id, UserID: f.owner.ID, Filename: "Local & test.pdf", StoragePath: "synthetic", Size: 100}); e != nil {
			t.Fatal(e)
		}
	}
	check := func() {
		t.Helper()
		for _, u := range []*storage.User{f.owner, f.guest} {
			cal := f.original.CalendarID
			if u == f.guest {
				cal = f.received.CalendarID
			}
			for _, version := range []string{"12.1", "14.1", "16.0", "16.1"} {
				for _, filter := range []int{0, 4, 5, 6, 7} {
					ctx := context.WithValue(f.ctx, easVersionKey{}, version)
					ctx = context.WithValue(ctx, preferencesKey{}, syncPreferences{Filter: filter})
					objects, e := st.ListCalendarObjects(ctx, cal)
					if e != nil {
						t.Fatal(e)
					}
					var adds []calendarAdd
					if e = f.h.legacyVisitCalendarObjects(ctx, u, objects, func(a calendarAdd) error { adds = append(adds, a); return nil }); e != nil {
						t.Fatal(e)
					}
					want := renderCalendarSyncXML("key", cal, adds, nil)
					for _, driver := range []storage.Driver{st, calendarIndividualStore{st}} {
						h := &easHandler{store: driver, ms: f.h.ms, sender: f.h.sender}
						got, _, e := h.syncCalendar(ctx, u, cal, "key", false, nil)
						if e != nil || got != want {
							t.Fatalf("version=%s filter=%d user=%s differs: %v", version, filter, u.Email, e)
						}
						doc, e := parseProtocolXML([]byte(want))
						if e != nil {
							t.Fatal(e)
						}
						hashes, _ := snapshotItemHashes(kindCalendar, doc.find("Commands"), contextPreferences(ctx), nil)
						actual, e := h.calendarSnapshotHashes(ctx, u, cal)
						if e != nil || !reflect.DeepEqual(actual, hashes) {
							t.Fatalf("snapshot differs: %v", e)
						}
					}
				}
			}
		}
	}
	check()
	if e := st.SetCalendarAttachmentLinks("https://mail.example.test", bytes.Repeat([]byte{9}, 32)); e != nil {
		t.Fatal(e)
	}
	check()
	if _, e := f.h.wbCalendar(f.ctx, f.owner, f.original.CalendarID, calendarOp(t, "change", f.original.ID, `<Attendees/>`)); e != nil {
		t.Fatal(e)
	}
	check()
}

func TestCalendarProjectionBatchAvoidsIndividualOwnerReads(t *testing.T) {
	f := newMeetingFixture(t)
	spy := &calendarBatchSpy{Driver: f.st, reader: f.st.(storage.CalendarAttachmentBatchReader)}
	h := &easHandler{store: spy, ms: f.h.ms, sender: f.h.sender}
	ctx := context.WithValue(f.ctx, easVersionKey{}, "16.1")
	if _, _, e := h.syncCalendar(ctx, f.owner, f.original.CalendarID, "key", false, nil); e != nil {
		t.Fatal(e)
	}
	if spy.batches != 1 || spy.links != 0 || spy.files != 0 {
		t.Fatalf("owner did individual reads: %+v", spy)
	}
	if _, _, e := h.syncCalendar(ctx, f.guest, f.received.CalendarID, "key", false, nil); e != nil {
		t.Fatal(e)
	}
	if spy.batches != 2 || spy.links != 1 || spy.files != 1 {
		t.Fatalf("guest skipped revalidation: %+v", spy)
	}
}

func TestCalendarProjectionBatchMultipleChunks(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			ctx, h, u, id, _ := calendarSnapshotBenchFixture(t, driver, 503)
			objects, e := h.store.ListCalendarObjects(ctx, id)
			if e != nil {
				t.Fatal(e)
			}
			for _, i := range []int{0, 500, 502} {
				if _, e = h.store.CreateCalendarAttachment(ctx, &storage.CalendarAttachment{CalendarObjectID: objects[i].ID, UserID: u.ID, Filename: "Plan & details.pdf", Size: 100, StoragePath: "synthetic.pdf", EWSItemXML: strings.Repeat("x", 256<<10)}); e != nil {
					t.Fatal(e)
				}
			}
			for _, version := range []string{"12.1", "14.1", "16.0", "16.1"} {
				ctx := context.WithValue(ctx, easVersionKey{}, version)
				var adds []calendarAdd
				if e = h.legacyVisitCalendarObjects(ctx, u, objects, func(a calendarAdd) error { adds = append(adds, a); return nil }); e != nil {
					t.Fatal(e)
				}
				want := renderCalendarSyncXML("key", id, adds, nil)
				got, _, e := h.syncCalendar(ctx, u, id, "key", false, nil)
				if e != nil || got != want {
					t.Fatalf("multi-chunk XML changed for %s: %v", version, e)
				}
				doc, e := parseProtocolXML([]byte(want))
				if e != nil {
					t.Fatal(e)
				}
				hashes, _ := snapshotItemHashes(kindCalendar, doc.find("Commands"), contextPreferences(ctx), nil)
				actual, e := h.calendarSnapshotHashes(ctx, u, id)
				if e != nil || !reflect.DeepEqual(actual, hashes) {
					t.Fatalf("multi-chunk hashes changed for %s: %v", version, e)
				}
			}
		})
	}
}
