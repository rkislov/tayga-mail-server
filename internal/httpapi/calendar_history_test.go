// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

func TestCalendarHistoryWorker(t *testing.T) {
	f := newFileFixture(t)
	ctx, s, u := t.Context(), f.s, f.users[0]
	st := s.store
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.EnsureDAVDefaults(ctx, u))
	add := func(folder, raw string) {
		t.Helper()
		path, e := s.ms.EnsureFolder("owner@example.com", folder)
		must(e)
		mb, e := st.EnsureMailbox(ctx, u, folder, path)
		must(e)
		rel, size, e := s.ms.Deliver("owner@example.com", folder, []byte(raw))
		must(e)
		_, e = st.InsertMessage(ctx, &storage.Message{MailboxID: mb.ID, FilePath: rel, Size: size, InternalDate: time.Now().UTC()})
		must(e)
	}
	fixture := func(name string) string {
		b, e := os.ReadFile("../calutil/testdata/external-" + name + ".eml")
		must(e)
		return strings.ReplaceAll(string(b), "alice@example.com", "owner@example.com")
	}
	ya, ex := fixture("request"), fixture("exchange")
	move := strings.NewReplacer("SEQUENCE:0", "SEQUENCE:1", "20261224T100000", "20261225T140000", "20261224T110000", "20261225T150000").Replace(ya)
	cancel := strings.NewReplacer("method=REQUEST", "method=CANCEL", "METHOD:REQUEST", "METHOD:CANCEL", "SEQUENCE:3", "SEQUENCE:4", "STATUS:CONFIRMED", "STATUS:CANCELLED").Replace(ex)
	add("Archive", cancel)
	add("Archive", move)
	for i := 0; i < 101; i++ {
		add("INBOX", "Subject: ordinary\r\n\r\nlocal")
	}
	add("Archive", ya)
	add("INBOX", move)
	add("INBOX", ex)
	add("INBOX", cancel)
	add("INBOX", fixture("tnef"))
	add("Junk", strings.ReplaceAll(ya, "UID:", "UID:spam-"))
	add("Archive", strings.NewReplacer("Yandex", "Elsewhere", "UID:", "UID:other-").Replace(ya))
	add("Archive", "From: organizer@outside.example\r\nMIME-Version: 1.0\r\nContent-Type: multipart/report; boundary=report; report-type=delivery-status\r\n\r\n--report\r\n"+strings.ReplaceAll(ya, "UID:", "UID:bounce-")+"\r\n--report--\r\n")
	key := storage.CalendarHistoryPrefix + u
	const queued = `{"state":"queued"}`
	run := func(raw string) calendarHistoryJob {
		t.Helper()
		must(st.PutSetting(ctx, key, raw))
		jobs, e := st.CalendarHistoryJobs(ctx)
		must(e)
		must(s.processCalendarHistory(ctx, key, jobs[key]))
		if err := s.processCalendarHistory(ctx, key, jobs[key]); !errors.Is(err, storage.ErrJobLease) {
			t.Fatal("stale claim", err)
		}
		got, _, e := st.GetSetting(ctx, key)
		must(e)
		var j calendarHistoryJob
		must(json.Unmarshal([]byte(got), &j))
		if j.State != "done" || j.Scanned != 110 || j.Excluded != 1 || j.Failed != 0 || j.Yandex != 3 || j.Exchange != 4 {
			t.Fatalf("history %+v", j)
		}
		return j
	}
	if j := run(queued); j.Applied != 5 {
		t.Fatal(j)
	}
	if j := run(`{"state":"running","claim":"abandoned","attempts":1,"until":"2000-01-01T00:00:00Z"}`); j.Applied != 0 || j.Attempts != 2 {
		t.Fatal(j)
	}
	invites, e := st.ListCalendarInvitesForUser(ctx, u, false)
	must(e)
	if len(invites) != 3 {
		t.Fatal("invites", len(invites))
	}
	cal, e := st.GetCalendarByName(ctx, u, "default")
	must(e)
	events, e := st.ListCalendarObjects(ctx, cal.ID)
	must(e)
	if len(events) != 3 {
		t.Fatal("events", len(events))
	}
	var moved, cancelled int
	for _, o := range events {
		if strings.Contains(o.Data, "STATUS:CANCELLED") {
			cancelled++
		}
		if o.UID == "ya-local-check@example.org" && o.DTStart.UTC().Format(time.RFC3339) == "2026-12-25T11:00:00Z" {
			moved++
		}
	}
	if moved != 1 || cancelled != 1 {
		t.Fatal(moved, cancelled)
	}
	inbox, e := st.ListCalendarSchedulingInbox(ctx, u)
	must(e)
	if len(inbox) != 0 {
		t.Fatal("old notifications emitted")
	}
	if _, e := st.ClaimCalendarDelivery(ctx); !errors.Is(e, storage.ErrNotFound) {
		t.Fatal("outgoing mail", e)
	}
	other, e := st.ListCalendarInvitesForUser(ctx, f.users[1], false)
	must(e)
	if len(other) > 0 {
		t.Fatal("another user affected")
	}
}
