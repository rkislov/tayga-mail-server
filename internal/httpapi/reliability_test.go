package httpapi

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/notify"
	"github.com/tayga/tms/internal/reliability"
	"github.com/tayga/tms/internal/storage"
)

func TestReliabilityGlobalAdminAndJournalReplay(t *testing.T) {
	f := newFileFixture(t)
	f.s.cfg.HTTP.Admins = []string{"owner@example.com"}
	if err := f.s.store.UpdateUserRoles(t.Context(), f.users[1], "tenant_admin"); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	calls := 0
	f.s.SetReliability(func() *reliability.Snapshot {
		calls++
		return &reliability.Snapshot{CheckedAt: at, SyncAvailable: true, SyncTotal: 1, Sync: []reliability.SyncGroup{{Email: "incident@example.test", Protocol: "ews"}}}
	})
	for user := range 2 {
		res := f.call(user, "GET", "/api/v1/admin/status", "", 200)
		if strings.Contains(res.Body.String(), "incident@example.test") != (user == 0) {
			t.Fatalf("unexpected visibility for user %d", user)
		}
	}
	if calls != 1 {
		t.Fatal("tenant admin queried reliability")
	}
	ev := notify.Event{ID: "health-fixture", Kind: notify.KindSystem, CreatedAt: at, Title: "FlowSync", Href: "admin"}
	_, err := f.s.store.(*storage.Store).CommitReliabilityAlert(t.Context(), "flowsync", "incident", f.s.cfg.HTTP.Admins, storage.UserNotification{EventID: ev.ID, CreatedAt: at, Payload: string(notify.Marshal(ev))}, "")
	if err != nil {
		t.Fatal(err)
	}
	h := notify.NewHub()
	h.DeliverCommitted(f.users[0], ev)
	f.s.SetNotify(h)
	check := func(user, want int) {
		t.Helper()
		var result struct{ Events []notify.Event }
		w := f.call(user, "GET", "/api/v1/notifications", "", 200)
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, v := range result.Events {
			if v.ID == ev.ID {
				count++
			}
		}
		if count != want {
			t.Fatalf("user %d got %d events, wanted %d", user, count, want)
		}
	}
	check(0, 1)
	f.s.SetNotify(notify.NewHub())
	check(0, 1)
	check(1, 0)
	check(2, 0)
}
