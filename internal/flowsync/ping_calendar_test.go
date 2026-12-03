package flowsync

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

type quietCalendarSpy struct {
	storage.Driver
	reader             storage.CalendarPingRevisionReader
	scans              int
	hook               func()
	revisionError      error
	revisionReads      int
	revisionHook       func(int)
	revisionBeforeHook func(int)
}

func (s *quietCalendarSpy) FlowSyncStateVersion(ctx context.Context, user, client, collection string) (string, error) {
	return s.Driver.(storage.FlowSyncStateVersionReader).FlowSyncStateVersion(ctx, user, client, collection)
}
func (s *quietCalendarSpy) FlowSyncStateWithVersion(ctx context.Context, user, client, collection string) (string, string, error) {
	return s.Driver.(storage.FlowSyncStateVersionReader).FlowSyncStateWithVersion(ctx, user, client, collection)
}

func (s *quietCalendarSpy) CalendarPingRevision(ctx context.Context, user, id string) (string, error) {
	if s.revisionError != nil {
		return "", s.revisionError
	}
	s.revisionReads++
	if s.revisionBeforeHook != nil {
		s.revisionBeforeHook(s.revisionReads)
	}
	token, err := s.reader.CalendarPingRevision(ctx, user, id)
	if s.revisionHook != nil {
		s.revisionHook(s.revisionReads)
	}
	return token, err
}
func (s *quietCalendarSpy) ReadCalendarAttachmentBatch(ctx context.Context, user string, ids []string, files bool) (map[string]storage.CalendarAttachmentBatch, error) {
	return s.Driver.(storage.CalendarAttachmentBatchReader).ReadCalendarAttachmentBatch(ctx, user, ids, files)
}
func (s *quietCalendarSpy) ListCalendarObjects(ctx context.Context, id string) ([]*storage.CalendarObject, error) {
	s.scans++
	objects, e := s.Driver.ListCalendarObjects(ctx, id)
	if s.hook != nil {
		hook := s.hook
		s.hook = nil
		hook()
	}
	return objects, e
}

func quietCalendarFixture(t testing.TB, driver string, count int) (context.Context, *easHandler, *storage.User, *storage.FlowSyncDevice, string, collectionState) {
	t.Helper()
	ctx, h, u, id, state := calendarSnapshotBenchFixture(t, driver, count)
	dev, e := h.store.EnsureFlowSyncDevice(ctx, u.ID, "quiet-ping", "test")
	if e != nil {
		t.Fatal(e)
	}
	state.Key = "1"
	if e = saveCollectionState(ctx, h.store, u.ID, dev.ID, id, state); e != nil {
		t.Fatal(e)
	}
	return ctx, h, u, dev, id, state
}

func TestQuietCalendarPingProofAndInvalidation(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			ctx, h, u, dev, id, state := quietCalendarFixture(t, driver, 3)
			base := h.store
			spy := &quietCalendarSpy{Driver: base, reader: base.(storage.CalendarPingRevisionReader)}
			h.store = spy
			proofs := map[string]calendarPingProof{}
			check := func(changed bool) {
				t.Helper()
				got, e := h.pingCollectionChanged(ctx, u, dev, id, proofs)
				if e != nil || got != changed {
					t.Fatalf("changed=%v wanted=%v: %v", got, changed, e)
				}
			}
			check(false)
			check(false)
			check(false)
			if spy.scans != 1 || len(proofs) != 1 {
				t.Fatal("quiet poll rebuilt snapshot", spy.scans)
			}
			// Changes in acknowledged state must force a real check even if the data
			// revision is identical. Response text does not itself change event hashes.
			state.Response = "new replay response"
			if e := saveCollectionState(ctx, base, u.ID, dev.ID, id, state); e != nil {
				t.Fatal(e)
			}
			check(false)
			if spy.scans != 2 {
				t.Fatal("state change reused proof")
			}
			proof := proofs[id]
			proof.window.until = time.Now().Add(-time.Second)
			proofs[id] = proof
			check(false)
			if spy.scans != 3 {
				t.Fatal("expired proof reused")
			}
			spy.revisionError = errors.New("revision unavailable")
			check(false)
			check(false)
			if spy.scans != 5 || len(proofs) != 0 {
				t.Fatal("revision failure did not fall back")
			}
			spy.revisionError = nil
			check(false)
			// A new Ping has no proof, regardless of earlier requests/devices/backends.
			other := map[string]calendarPingProof{}
			if got, e := h.pingCollectionChanged(ctx, u, dev, id, other); e != nil || got {
				t.Fatal(e)
			}
			if spy.scans != 7 {
				t.Fatal("proof leaked across request")
			}
			objects, e := base.ListCalendarObjects(ctx, id)
			if e != nil {
				t.Fatal(e)
			}
			data := strings.Replace(objects[0].Data, "SUMMARY:Event & details Ж", "SUMMARY:Changed & details Ж", 1)
			q := `UPDATE calendar_objects SET data=? WHERE id=?`
			if driver == "postgres" {
				q = `UPDATE calendar_objects SET data=$1 WHERE id=$2`
			}
			if _, e = base.DB().ExecContext(ctx, q, data, objects[0].ID); e != nil {
				t.Fatal(e)
			}
			check(true)
			if len(proofs) != 0 {
				t.Fatal("pending change acknowledged by Ping")
			}
			// An adapter with no revision capability must always use the full path.
			h.store = calendarIndividualStore{spy}
			spy.scans = 0
			for n := 0; n < 2; n++ {
				if _, e = h.pingCollectionChanged(ctx, u, dev, id, map[string]calendarPingProof{}); e != nil {
					t.Fatal(e)
				}
			}
			if spy.scans != 2 {
				t.Fatal("unsupported adapter skipped checks")
			}
		})
	}
}

func TestQuietCalendarPingRejectsRevisionChangedDuringSnapshot(t *testing.T) {
	ctx, h, u, dev, id, _ := quietCalendarFixture(t, "sqlite", 2)
	base := h.store
	objects, e := base.ListCalendarObjects(ctx, id)
	if e != nil {
		t.Fatal(e)
	}
	spy := &quietCalendarSpy{Driver: base, reader: base.(storage.CalendarPingRevisionReader)}
	h.store = spy
	spy.hook = func() {
		if _, e := base.DB().ExecContext(ctx, `UPDATE calendar_objects SET etag='changed-within-snapshot' WHERE id=?`, objects[0].ID); e != nil {
			t.Fatal(e)
		}
	}
	proofs := map[string]calendarPingProof{}
	for n := 0; n < 2; n++ {
		got, e := h.pingCollectionChanged(ctx, u, dev, id, proofs)
		if e != nil || got {
			t.Fatal(got, e)
		}
		if n == 0 && len(proofs) != 0 {
			t.Fatal("unstable revision cached")
		}
	}
	if spy.scans != 2 || len(proofs) != 1 {
		t.Fatal("stable followup not cached", spy.scans)
	}
}

func TestQuietCalendarPingSeesSharedFileRevocation(t *testing.T) {
	f := newMeetingFixture(t)
	ctx := context.WithValue(f.ctx, easVersionKey{}, "16.1")
	dev, e := f.st.EnsureFlowSyncDevice(ctx, f.guest.ID, "guest-quiet", "test")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.st.CreateCalendarAttachment(ctx, &storage.CalendarAttachment{CalendarObjectID: f.original.ID, UserID: f.owner.ID, Filename: "Private.pdf", StoragePath: "synthetic.pdf", Size: 100}); e != nil {
		t.Fatal(e)
	}
	items, _, e := f.h.collectionSnapshot(ctx, f.guest, f.received.CalendarID, collectionState{})
	if e != nil {
		t.Fatal(e)
	}
	if e = saveCollectionState(ctx, f.st, f.guest.ID, dev.ID, f.received.CalendarID, collectionState{Key: "1", Items: items}); e != nil {
		t.Fatal(e)
	}
	proofs := map[string]calendarPingProof{}
	for n := 0; n < 2; n++ {
		if changed, e := f.h.pingCollectionChanged(ctx, f.guest, dev, f.received.CalendarID, proofs); e != nil || changed {
			t.Fatal(changed, e)
		}
	}
	if len(proofs) != 1 {
		t.Fatal("guest quiet fixture not cached")
	}
	if _, e = f.h.wbCalendar(ctx, f.owner, f.original.CalendarID, calendarOp(t, "change", f.original.ID, `<Attendees/>`)); e != nil {
		t.Fatal(e)
	}
	changed, e := f.h.pingCollectionChanged(ctx, f.guest, dev, f.received.CalendarID, proofs)
	if e != nil || !changed {
		t.Fatal("revoked organizer file stayed quiet", changed, e)
	}
}

func TestCalendarPingTimeWindow(t *testing.T) {
	now := time.Date(2026, 3, 31, 10, 0, 0, 0, time.UTC)
	for _, filter := range []int{4, 5, 6, 7} {
		w := newCalendarPingWindow(now)
		end := filterCutoff(filter, now).Add(30 * time.Second)
		w.event(&storage.CalendarObject{DTEnd: &end}, syncPreferences{Filter: filter})
		if !w.valid(now.Add(29*time.Second)) || w.valid(now.Add(30*time.Second)) {
			t.Fatal("time filter deadline missed", filter, w)
		}
	}
	// Monthly AddDate can re-include an excluded event on the next UTC day.
	w := newCalendarPingWindow(now)
	excluded := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	w.event(&storage.CalendarObject{DTEnd: &excluded}, syncPreferences{Filter: 5})
	if w.valid(time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatal("month normalization crossed midnight")
	}
	w = newCalendarPingWindow(now)
	if w.valid(now.Add(-time.Nanosecond)) {
		t.Fatal("wall-clock rollback reused proof")
	}
	expires := now.Add(20 * time.Second)
	raw, _ := json.Marshal(struct{ Expires int64 }{expires.Unix()})
	w.links([]storage.CalendarAttachmentLink{{URL: "https://mail.example.test/calendar-download/" + base64.RawURLEncoding.EncodeToString(raw) + ".signature"}})
	if !w.valid(now.Add(19*time.Second)) || w.valid(expires) {
		t.Fatal("link expiry missed")
	}
	w = newCalendarPingWindow(now)
	w.links([]storage.CalendarAttachmentLink{{URL: "malformed"}})
	if w.valid(now) {
		t.Fatal("unreadable expiry accepted")
	}
}

func TestQuietCalendarPingRejectsTransientDependencyGraph(t *testing.T) {
	f := newMeetingFixture(t)
	ctx := context.WithValue(f.ctx, easVersionKey{}, "16.1")
	other, e := f.st.EnsureCalendar(ctx, f.owner.ID, "other-source", "Other source")
	if e != nil {
		t.Fatal(e)
	}
	sourceID, fileID := storage.NewID(), storage.NewID()
	create := func() {
		t.Helper()
		if _, e := f.st.DB().ExecContext(ctx, `INSERT INTO calendar_objects(id,calendar_id,uid,href_name,etag,data,size,component,dtstart,dtend) SELECT ?,?,uid,'second.ics',etag,data,size,component,dtstart,dtend FROM calendar_objects WHERE id=?`, sourceID, other.ID, f.original.ID); e != nil {
			t.Fatal(e)
		}
		if _, e := f.st.CreateCalendarAttachment(ctx, &storage.CalendarAttachment{ID: fileID, CalendarObjectID: sourceID, UserID: f.owner.ID, Filename: "Transient.pdf", StoragePath: "synthetic.pdf", Size: 100}); e != nil {
			t.Fatal(e)
		}
	}
	remove := func() {
		t.Helper()
		if _, e := f.st.DB().ExecContext(ctx, `DELETE FROM calendar_objects WHERE id=?`, sourceID); e != nil {
			t.Fatal(e)
		}
	}
	create()
	dev, e := f.st.EnsureFlowSyncDevice(ctx, f.guest.ID, "transient-ping", "test")
	if e != nil {
		t.Fatal(e)
	}
	items, _, e := f.h.collectionSnapshot(ctx, f.guest, f.received.CalendarID, collectionState{})
	if e != nil {
		t.Fatal(e)
	}
	if e = saveCollectionState(ctx, f.st, f.guest.ID, dev.ID, f.received.CalendarID, collectionState{Key: "1", Items: items}); e != nil {
		t.Fatal(e)
	}
	remove() // The acknowledged source is now gone before the poll begins.
	spy := &quietCalendarSpy{Driver: f.st, reader: f.st.(storage.CalendarPingRevisionReader)}
	spy.hook = create // Reappear while constructing the snapshot, matching the old ACK.
	spy.revisionBeforeHook = func(n int) {
		if n == 2 {
			remove()
		}
	} // Gone again before the final guard.
	f.h.store = spy
	proofs := map[string]calendarPingProof{}
	changed, e := f.h.pingCollectionChanged(ctx, f.guest, dev, f.received.CalendarID, proofs)
	if e != nil || changed || len(proofs) != 0 {
		t.Fatal("transient graph cached a false quiet proof", changed, e, len(proofs))
	}
	changed, e = f.h.pingCollectionChanged(ctx, f.guest, dev, f.received.CalendarID, proofs)
	if e != nil || !changed {
		t.Fatal("pending source deletion missed", changed, e)
	}
}

func TestQuietCalendarPingPollingSkipsUnchangedTickAndWakes(t *testing.T) {
	if testing.Short() {
		t.Skip("two real five-second Ping ticks")
	}
	ctx, h, u, dev, id, _ := quietCalendarFixture(t, "sqlite", 2)
	base := h.store
	spy := &quietCalendarSpy{Driver: base, reader: base.(storage.CalendarPingRevisionReader)}
	h.store = spy
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ready := make(chan struct{})
	done := make(chan error, 1)
	spy.revisionHook = func(n int) {
		if n == 3 {
			close(ready)
		}
	}
	go func() {
		select {
		case <-ready:
		case <-ctx.Done():
			done <- ctx.Err()
			return
		}
		objects, e := base.ListCalendarObjects(ctx, id)
		if e == nil {
			_, e = base.CreateCalendarAttachment(ctx, &storage.CalendarAttachment{CalendarObjectID: objects[0].ID, UserID: u.ID, Filename: "Tick.pdf", StoragePath: "synthetic.pdf", Size: 100})
		}
		done <- e
	}()
	result, e := h.ping(ctx, u, dev, []byte(`<Ping><HeartbeatInterval>60</HeartbeatInterval><Folders><Folder><Id>`+id+`</Id></Folder></Folders></Ping>`))
	if writeErr := <-done; writeErr != nil {
		t.Fatal(writeErr)
	}
	if e != nil || !strings.Contains(result, "<Status>2</Status>") {
		t.Fatal("Ping did not wake", result, e)
	}
	if spy.scans != 2 {
		t.Fatalf("unchanged tick scanned calendar: %d scans", spy.scans)
	}
}
