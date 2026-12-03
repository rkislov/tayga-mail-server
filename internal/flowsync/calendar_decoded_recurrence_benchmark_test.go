package flowsync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/calutil"
	"github.com/tayga/tms/internal/storage"
)

func BenchmarkCalendarRecurrenceEncoding(b *testing.B) {
	base := recurrenceData("20260301T090000Z", "FREQ=DAILY;COUNT=8")
	base = strings.Replace(base, "SUMMARY:Series", "DESCRIPTION:"+strings.Repeat("Calendar details & notes Ж ", 160)+"\r\nSUMMARY:Series", 1)
	changed := base
	for i := 2; i <= 5; i++ {
		id, e := calutil.RecurrenceIDAtIndex(changed, i)
		if e != nil {
			b.Fatal(e)
		}
		summary := "Edited Ж & details"
		changed, _, _, e = calutil.ChangeOccurrence(changed, id, calutil.OccurrenceChange{Summary: &summary})
		if e != nil {
			b.Fatal(e)
		}
	}
	zone, e := calutil.SetClientTimezone(base, "America/New_York")
	if e != nil {
		b.Fatal(e)
	}
	for _, tc := range []struct{ name, data string }{{"daily", base}, {"timezone", zone}, {"exceptions-4", changed}} {
		b.Run(tc.name, func(b *testing.B) {
			ctx := context.WithValue(context.Background(), easVersionKey{}, "16.1")
			want, e := legacyRecurrenceXML(ctx, tc.data, "")
			if e != nil {
				b.Fatal(e)
			}
			for _, mode := range []string{"previous", "decoded"} {
				b.Run(mode, func(b *testing.B) {
					b.ReportAllocs()
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						var got string
						var e error
						if mode == "previous" {
							got, e = legacyRecurrenceXML(ctx, tc.data, "")
						} else {
							got, e = calendarRecurrenceXML(ctx, tc.data, "")
						}
						if e != nil || got != want {
							b.Fatal("wire changed", e)
						}
					}
				})
			}
		})
	}
}

// Snapshot orchestration matches collectionSnapshot, with only the frozen
// visitor swapped in. Both cases use the same schema and signing settings.
func legacyRecurrenceSnapshot(ctx context.Context, h *easHandler, u *storage.User, id string, state collectionState) (map[string]string, map[string]string, error) {
	if _, e := h.resolveCollection(ctx, u.ID, id); e != nil {
		return nil, nil, e
	}
	objects, e := h.store.ListCalendarObjects(ctx, id)
	if e != nil {
		return nil, nil, e
	}
	current := make(map[string]string, len(objects))
	prefs := contextPreferences(ctx).hash()
	e = h.legacyRecurrenceVisitCalendarObjects(ctx, u, objects, func(a calendarAdd) error {
		hash := sha256.New()
		if e := writeCalendarSnapshotCanonical(hash, a); e != nil {
			return e
		}
		hash.Write([]byte(prefs))
		current[a.ServerID] = hex.EncodeToString(hash.Sum(nil))
		return nil
	})
	if e != nil {
		return nil, nil, e
	}
	_, previous := snapshotItemHashes(kindCalendar, nil, contextPreferences(ctx), state.Items)
	return current, previous, nil
}

func BenchmarkCalendarRecurringSnapshot(b *testing.B) {
	for _, driver := range []string{"sqlite", "postgres"} {
		b.Run(driver, func(b *testing.B) {
			ctx, h, u, id, state := calendarSnapshotRecurrenceFixture(b, driver, 1000, 1)
			old, previous, e := legacyRecurrenceSnapshot(ctx, h, u, id, state)
			if e != nil || !reflect.DeepEqual(old, state.Items) || !reflect.DeepEqual(previous, state.Items) {
				b.Fatal("fixture changed", e)
			}
			for _, mode := range []string{"previous", "decoded"} {
				b.Run(mode, func(b *testing.B) {
					b.ReportAllocs()
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						var current, previous map[string]string
						var e error
						if mode == "previous" {
							current, previous, e = legacyRecurrenceSnapshot(ctx, h, u, id, state)
						} else {
							current, previous, e = h.collectionSnapshot(ctx, u, id, state)
						}
						if e != nil || len(current) != 1000 || len(previous) != 1000 {
							b.Fatal("snapshot lost data", e)
						}
					}
				})
			}
		})
	}
}
