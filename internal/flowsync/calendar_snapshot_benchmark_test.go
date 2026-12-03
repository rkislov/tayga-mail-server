package flowsync

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func calendarSnapshotBenchFixture(b testing.TB, driver string, count int) (context.Context, *easHandler, *storage.User, string, collectionState) {
	return calendarSnapshotRecurrenceFixture(b, driver, count, 10)
}

func calendarSnapshotRecurrenceFixture(b testing.TB, driver string, count, recurrenceEvery int) (context.Context, *easHandler, *storage.User, string, collectionState) {
	b.Helper()
	ctx := context.Background()
	var st storage.Driver
	var u *storage.User
	var h *easHandler
	if driver == "sqlite" {
		ctx, st, u, h, _, _ = syncFixture(b)
	} else {
		st, _ = postgresfixture.Open(b)
		tenant, e := st.CreateTenant(ctx, "calendar-bench")
		if e != nil {
			b.Fatal(e)
		}
		domain, e := st.CreateDomain(ctx, tenant.ID, "calendar-bench.test")
		if e != nil {
			b.Fatal(e)
		}
		u, e = st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: "user@calendar-bench.test", LocalPart: "user", Enabled: true})
		if e != nil {
			b.Fatal(e)
		}
		if e = st.EnsureDAVDefaults(ctx, u.ID); e != nil {
			b.Fatal(e)
		}
		h = &easHandler{store: st, ms: mailstore.New(filepath.Join(b.TempDir(), "mail"))}
	}
	cal, e := st.GetCalendarByName(ctx, u.ID, "default")
	if e != nil {
		b.Fatal(e)
	}
	// Production configures signed attachment links. Keep its ownership and
	// invitation checks enabled, even though these owner events have no files.
	if e = st.(*storage.Store).SetCalendarAttachmentLinks("https://mail.example.test", bytes.Repeat([]byte{17}, 32)); e != nil {
		b.Fatal(e)
	}
	description := strings.Repeat("Calendar details & notes <plan> Ж; ", 120)
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("calendar-bench-%d", i)
		extra := ""
		if i%recurrenceEvery == 0 {
			extra = "RRULE:FREQ=DAILY;COUNT=3\r\n"
		}
		data := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:" + id + "\r\nSUMMARY:Event & details Ж\r\nDTSTAMP:20261201T100000Z\r\nDTSTART:20261210T100000Z\r\nDTEND:20261210T110000Z\r\nLOCATION:Room\r\nDESCRIPTION:" + description + "\r\n" + extra + "END:VEVENT\r\nEND:VCALENDAR\r\n"
		if _, e = st.UpsertCalendarObject(ctx, &storage.CalendarObject{CalendarID: cal.ID, UID: id, HrefName: id + ".ics", Component: "VEVENT", Data: data}); e != nil {
			b.Fatal(e)
		}
	}
	ctx = context.WithValue(ctx, easVersionKey{}, "16.1")
	ctx = context.WithValue(ctx, preferencesKey{}, syncPreferences{Bodies: []bodyPreference{{Type: "1", Size: 32768, HasSize: true}}})
	current, _, e := h.collectionSnapshot(ctx, u, cal.ID, collectionState{})
	if e != nil || len(current) != count {
		b.Fatalf("invalid calendar fixture: %d %v", len(current), e)
	}
	return ctx, h, u, cal.ID, collectionState{Items: current, Preferences: contextPreferences(ctx)}
}

// Paired binaries use the same fixtures; the documented build overlay selects
// the prior snapshot/projection implementation for each optimization stage.
func BenchmarkCalendarPingSnapshot(b *testing.B) {
	for _, driver := range []string{"sqlite", "postgres"} {
		for _, count := range []int{1, 100, 1000} {
			b.Run(fmt.Sprintf("%s/%d", driver, count), func(b *testing.B) {
				ctx, h, u, id, state := calendarSnapshotBenchFixture(b, driver, count)
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					current, previous, e := h.collectionSnapshot(ctx, u, id, state)
					if e != nil || len(current) != count || len(previous) != count {
						b.Fatalf("snapshot lost data: %v", e)
					}
				}
			})
		}
	}
}

func BenchmarkCalendarCanonicalEncoding(b *testing.B) {
	a := calendarAdd{ServerID: "event", Subject: "Встреча & план", UID: "uid", StartTime: "20261210T100000Z", EndTime: "20261210T110000Z", Body: strings.Repeat("Details & notes <plan> Ж ", 160), MeetingXML: `<BusyStatus xmlns="Calendar:">2</BusyStatus>`, AttachmentsXML: `<Attachments xmlns="AirSyncBase:"></Attachments>`}
	for _, mode := range []string{"legacy", "streamed"} {
		b.Run(mode, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if mode == "legacy" {
					doc, e := parseProtocolXML([]byte(renderCalendarSyncXML("key", "collection", []calendarAdd{a}, nil)))
					if e != nil {
						b.Fatal(e)
					}
					_ = doc.find("Commands").Children[0].render()
				} else {
					if _, e := calendarSnapshotCanonical(a); e != nil {
						b.Fatal(e)
					}
				}
			}
		})
	}
}

// Reuse one populated schema between both paths to separate rendering cost
// from fixture/schema churn. Both paths use the current authorization queries.
func BenchmarkCalendarSnapshotSameFixture(b *testing.B) {
	for _, driver := range []string{"sqlite", "postgres"} {
		b.Run(driver, func(b *testing.B) {
			ctx, h, u, id, state := calendarSnapshotBenchFixture(b, driver, 1000)
			for _, mode := range []string{"legacy-xml", "streamed-hash"} {
				b.Run(mode, func(b *testing.B) {
					b.ReportAllocs()
					for i := 0; i < b.N; i++ {
						var current, previous map[string]string
						var err error
						if mode == "legacy-xml" {
							if _, err = h.resolveCollection(ctx, u.ID, id); err != nil {
								b.Fatal(err)
							}
							current, previous, err = legacyCalendarSnapshot(ctx, h, u, id, state)
						} else {
							current, previous, err = h.collectionSnapshot(ctx, u, id, state)
						}
						if err != nil || len(current) != 1000 || len(previous) != 1000 {
							b.Fatalf("snapshot lost data: %v", err)
						}
					}
				})
			}
		})
	}
}

// Same schema and current parsed projection in both modes; only the optional
// batch capability is hidden in the individual path. File blobs are not read.
func BenchmarkCalendarProjectionReads(b *testing.B) {
	for _, driver := range []string{"sqlite", "postgres"} {
		for _, withFiles := range []bool{false, true} {
			b.Run(fmt.Sprintf("%s/files-%t", driver, withFiles), func(b *testing.B) {
				ctx, h, u, id, state := calendarSnapshotBenchFixture(b, driver, 1000)
				if withFiles {
					objects, e := h.store.ListCalendarObjects(ctx, id)
					if e != nil {
						b.Fatal(e)
					}
					for _, o := range objects {
						if _, e = h.store.CreateCalendarAttachment(ctx, &storage.CalendarAttachment{CalendarObjectID: o.ID, UserID: u.ID, Filename: "Plan.pdf", StoragePath: "synthetic.pdf", ContentType: "application/pdf", Size: 1 << 20}); e != nil {
							b.Fatal(e)
						}
					}
				}
				store := h.store
				for _, mode := range []string{"individual", "batch"} {
					b.Run(mode, func(b *testing.B) {
						h.store = store
						if mode == "individual" {
							h.store = calendarIndividualStore{store}
						}
						b.ReportAllocs()
						b.ResetTimer()
						for i := 0; i < b.N; i++ {
							got, _, e := h.collectionSnapshot(ctx, u, id, state)
							if e != nil || len(got) != 1000 {
								b.Fatalf("snapshot lost data: %v", e)
							}
						}
					})
				}
			})
		}
	}
}
