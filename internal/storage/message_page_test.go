package storage_test

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestMessagePageMatchesFullDateOrdering(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			ctx := context.Background()
			var st storage.Driver
			if driver == "postgres" {
				st, _ = postgresfixture.Open(t)
			} else {
				var err error
				st, err = storage.Open(ctx, config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "page.db")}})
				if err != nil {
					t.Fatal(err)
				}
				defer st.Close()
			}
			tenant, err := st.CreateTenant(ctx, "page")
			if err != nil {
				t.Fatal(err)
			}
			domain, err := st.CreateDomain(ctx, tenant.ID, "page.test")
			if err != nil {
				t.Fatal(err)
			}
			user, err := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: "user@page.test", LocalPart: "user", Enabled: true})
			if err != nil {
				t.Fatal(err)
			}
			box, err := st.EnsureMailbox(ctx, user.ID, "INBOX", "")
			if err != nil {
				t.Fatal(err)
			}
			empty, err := st.EnsureMailbox(ctx, user.ID, "empty", "")
			if err != nil {
				t.Fatal(err)
			}
			base := time.Date(2026, 1, 1, 12, 0, 0, 123456000, time.UTC)
			for i, id := range []string{"a", "Z", "z", "é", "Ж", "b", "c", "d"} {
				_, err = st.InsertMessage(ctx, &storage.Message{ID: id, MailboxID: box.ID, UID: int64(i + 1), InternalDate: base.Add(time.Duration(i/3) * time.Second), FilePath: "synthetic", Subject: fmt.Sprint(i), Size: int64(i + 1)})
				if err != nil {
					t.Fatal(err)
				}
			}
			if driver == "sqlite" {
				for id, stamp := range map[string]string{"a": "2026-01-01 15:00:00.123456001 +0300 +0300", "Z": "2026-01-01T12:00:00.123456002Z", "z": "2026-01-01 07:00:00.123456000-05:00"} {
					if _, err = st.DB().Exec(`UPDATE messages SET internal_date=? WHERE id=?`, stamp, id); err != nil {
						t.Fatal(err)
					}
				}
			}
			all, err := st.ListMessages(ctx, box.ID)
			if err != nil {
				t.Fatal(err)
			}
			reader := st.(storage.MessagePageReader)
			for _, asc := range []bool{false, true} {
				sort.Slice(all, func(i, j int) bool {
					a, b := all[i], all[j]
					if a.InternalDate.Equal(b.InternalDate) {
						if asc {
							return a.ID < b.ID
						}
						return a.ID > b.ID
					}
					if asc {
						return a.InternalDate.Before(b.InternalDate)
					}
					return a.InternalDate.After(b.InternalDate)
				})
				for _, offset := range []int{-1, 0, 2, 7, 8, 100, int(^uint(0) >> 1)} {
					page, e := reader.ListMessagePage(ctx, box.ID, 3, offset, asc)
					if e != nil {
						t.Fatal(e)
					}
					start := min(max(offset, 0), len(all))
					want := all[start : start+min(3, len(all)-start)]
					if page.Total != len(all) || page.Offset != start || len(page.Messages) != len(want) {
						t.Fatalf("page metadata: %+v", page)
					}
					for i := range want {
						if !reflect.DeepEqual(page.Messages[i], want[i]) {
							t.Fatalf("ascending=%v offset=%d: got %+v want %+v", asc, offset, page.Messages[i], want[i])
						}
					}
				}
			}
			page, err := reader.ListMessagePage(ctx, empty.ID, 50, 100, false)
			if err != nil || page.Total != 0 || page.Offset != 0 || len(page.Messages) != 0 {
				t.Fatalf("empty: %+v %v", page, err)
			}
		})
	}
}
