package flowsync

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

func BenchmarkQuietCalendarPing(b *testing.B) {
	for _, driver := range []string{"sqlite", "postgres"} {
		for _, count := range []int{1, 1000} {
			b.Run(fmt.Sprintf("%s/%d", driver, count), func(b *testing.B) {
				ctx, h, u, dev, id, _ := quietCalendarFixture(b, driver, count)
				for _, mode := range []string{"full-poll", "first-poll", "quiet-poll"} {
					b.Run(mode, func(b *testing.B) {
						proofs := map[string]calendarPingProof{}
						if changed, e := h.pingCollectionChanged(ctx, u, dev, id, proofs); e != nil || changed {
							b.Fatal(changed, e)
						}
						b.ReportAllocs()
						b.ResetTimer()
						for i := 0; i < b.N; i++ {
							var changed bool
							var e error
							if mode == "full-poll" {
								state, err := loadCollectionState(ctx, h.store, u.ID, dev.ID, id)
								if err != nil {
									b.Fatal(err)
								}
								current, previous, err := h.collectionSnapshot(context.WithValue(ctx, preferencesKey{}, state.Preferences), u, id, state)
								if err != nil {
									b.Fatal(err)
								}
								ids, _, _ := diffItems(previous, current, 1)
								changed = len(ids) > 0
							} else {
								if mode == "first-poll" {
									proofs = map[string]calendarPingProof{}
								}
								changed, e = h.pingCollectionChanged(ctx, u, dev, id, proofs)
							}
							if e != nil || changed {
								b.Fatal(changed, e)
							}
						}
					})
				}
			})
		}
	}
}

type quietTrigger struct{ table, name, sql string }

func quietBenchmarkTriggers(b *testing.B, st storage.Driver, driver string) func(bool) {
	b.Helper()
	var all []quietTrigger
	if driver == "postgres" {
		rows, e := st.DB().Query(`SELECT c.relname,t.tgname FROM pg_trigger t JOIN pg_class c ON c.oid=t.tgrelid JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND NOT t.tgisinternal AND t.tgname LIKE 'tms_ping_%'`)
		if e != nil {
			b.Fatal(e)
		}
		for rows.Next() {
			var t quietTrigger
			if e = rows.Scan(&t.table, &t.name); e != nil {
				rows.Close()
				b.Fatal(e)
			}
			all = append(all, t)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			b.Fatal(e)
		}
	} else {
		rows, e := st.DB().Query(`SELECT name,sql FROM sqlite_master WHERE type='trigger' AND name LIKE 'tms_ping_%'`)
		if e != nil {
			b.Fatal(e)
		}
		for rows.Next() {
			var t quietTrigger
			if e = rows.Scan(&t.name, &t.sql); e != nil {
				rows.Close()
				b.Fatal(e)
			}
			all = append(all, t)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			b.Fatal(e)
		}
	}
	return func(enabled bool) {
		for _, t := range all {
			var query string
			if driver == "postgres" {
				action := "DISABLE"
				if enabled {
					action = "ENABLE"
				}
				query = `ALTER TABLE "` + t.table + `" ` + action + ` TRIGGER "` + t.name + `"`
			} else {
				if _, e := st.DB().Exec(`DROP TRIGGER IF EXISTS "` + t.name + `"`); e != nil {
					b.Fatal(e)
				}
				if !enabled {
					continue
				}
				query = t.sql
			}
			if _, e := st.DB().Exec(query); e != nil {
				b.Fatal(e)
			}
		}
	}
}

// Frozen pre-revision metadata calls: no booking transaction, two SQL writes.
func previousCalendarAttachmentPair(ctx context.Context, st storage.Driver, driver, object, user string) error {
	id := storage.NewID()
	name := filepath.Base(strings.TrimSpace("Plan.pdf"))
	now := time.Now().UTC()
	query := `INSERT INTO calendar_attachments(id,calendar_object_id,user_id,filename,content_type,size,storage_path,created_at,ews_item_type,ews_item_xml) VALUES (?,?,?,?,?,?,?,?,?,?)`
	rebind := func(q string) string {
		if driver != "postgres" {
			return q
		}
		n := 0
		var out strings.Builder
		for _, r := range q {
			if r == '?' {
				n++
				out.WriteString("$" + strconv.Itoa(n))
			} else {
				out.WriteRune(r)
			}
		}
		return out.String()
	}
	if _, e := st.DB().ExecContext(ctx, rebind(query), id, object, user, name, "application/octet-stream", 100, "synthetic.pdf", now, "", ""); e != nil {
		return e
	}
	result, e := st.DB().ExecContext(ctx, rebind(`DELETE FROM calendar_attachments WHERE id=?`), id)
	if e != nil {
		return e
	}
	n, e := result.RowsAffected()
	if e == nil && n == 0 {
		return storage.ErrNotFound
	}
	return e
}

func BenchmarkCalendarPingWriteCost(b *testing.B) {
	for _, driver := range []string{"sqlite", "postgres"} {
		for _, operation := range []string{"event-update", "attachment-pair"} {
			b.Run(driver+"/"+operation, func(b *testing.B) {
				ctx, h, u, id, _ := calendarSnapshotBenchFixture(b, driver, 1)
				objects, e := h.store.ListCalendarObjects(ctx, id)
				if e != nil {
					b.Fatal(e)
				}
				object := objects[0]
				toggle := quietBenchmarkTriggers(b, h.store, driver)
				for _, mode := range []string{"previous", "revisions"} {
					b.Run(mode, func(b *testing.B) {
						if mode == "previous" {
							toggle(false)
						} else {
							toggle(true)
						}
						b.ReportAllocs()
						b.ResetTimer()
						for i := 0; i < b.N; i++ {
							if operation == "event-update" {
								obj := *object
								obj.Data = strings.Replace(object.Data, "SUMMARY:Event", fmt.Sprintf("SUMMARY:Event-%d", i%2), 1)
								if _, e = h.store.UpsertCalendarObject(ctx, &obj); e != nil {
									b.Fatal(e)
								}
							} else if mode == "previous" {
								if e = previousCalendarAttachmentPair(ctx, h.store, driver, object.ID, u.ID); e != nil {
									b.Fatal(e)
								}
							} else {
								file, err := h.store.CreateCalendarAttachment(ctx, &storage.CalendarAttachment{CalendarObjectID: object.ID, UserID: u.ID, Filename: "Plan.pdf", Size: 100, StoragePath: "synthetic.pdf"})
								if err != nil {
									b.Fatal(err)
								}
								if e = h.store.DeleteCalendarAttachment(ctx, file.ID); e != nil {
									b.Fatal(e)
								}
							}
						}
						b.StopTimer()
					})
				}
			})
		}
	}
}
