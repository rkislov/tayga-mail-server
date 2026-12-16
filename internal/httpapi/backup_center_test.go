package httpapi

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/backup/center"
	"github.com/tayga/tms/internal/storage"
)

func TestBackupCenterAccessAndVerification(t *testing.T) {
	f := newFileFixture(t)
	ctx := t.Context()
	cfg := f.s.cfg
	cfg.HTTP.Admins = []string{"owner@example.com"}
	cfg.Storage.Driver = "sqlite"
	cfg.Storage.Postgres.DSN = "must-not-leak"
	cfg.Mailstore.Root = t.TempDir()
	cfg.Reliability.BackupDir = t.TempDir()
	cfg.Reliability.MinFreeBytes, cfg.Reliability.MinFreePercent = 0, 0
	f.s.SetBackupCenter(center.New(ctx, cfg, f.s.store.(*storage.Store), f.s.log, nil))
	if err := f.s.store.UpdateUserRoles(ctx, f.users[1], "tenant_admin"); err != nil {
		t.Fatal(err)
	}
	const base = "/api/v1/admin/backups"
	for _, pair := range [][2]string{{"GET", ""}, {"PUT", "/schedule"}, {"POST", "/run"}, {"POST", "/verify"}} {
		f.call(-1, pair[0], base+pair[1], "", 401)
		f.call(1, pair[0], base+pair[1], "", 403)
		f.call(2, pair[0], base+pair[1], "", 403)
	}
	get := func() center.Status {
		t.Helper()
		w := f.call(0, "GET", base, "", 200)
		for _, value := range []string{"must-not-leak", cfg.Reliability.BackupDir, cfg.Mailstore.Root, "digests"} {
			if strings.Contains(w.Body.String(), value) {
				t.Fatal("exposed private storage details")
			}
		}
		var state center.Status
		if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	if status := get(); !status.Available || status.Schedule.Enabled || len(status.Targets) != 1 {
		t.Fatal(status)
	}
	f.call(0, "GET", base+"/run", "", 405)
	for _, bad := range []string{`{"target":"../../etc"}`, `{"target":"local","dir":"/tmp"}`, `{"target":"local"} {}`, strings.Repeat(" ", 4096) + `{"target":"local"}`} {
		f.call(0, "POST", base+"/run", bad, 400)
	}
	f.call(0, "POST", base+"/verify", `{"id":"../x"}`, 400)
	const schedule = `{"enabled":true,"target":"local","rotate":true,"frequency":"weekly","time":"03:30","weekday":2,"timezone":"Europe/Moscow","keep_last":3,"keep_days":14}`
	f.call(0, "PUT", base+"/schedule", strings.Replace(schedule, ":14", ":13", 1), 400)
	f.call(0, "PUT", base+"/schedule", schedule, 200)
	if status := get(); status.NextRun == nil || !status.Schedule.Enabled {
		t.Fatal(status)
	}
	wait := func() center.Job {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); {
			state := get()
			if !state.Running && len(state.History) > 0 {
				return state.History[0]
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatal("job timeout")
		return center.Job{}
	}
	f.call(0, "POST", base+"/run", `{"target":"local"}`, 202)
	j := wait()
	if !j.CanVerify || !j.Verified || j.State != "ok" {
		t.Fatal(j)
	}
	f.call(0, "POST", base+"/verify", `{"id":"`+j.ID+`"}`, 202)
	if v := wait(); v.State != "ok" || v.SourceID != j.ID || !v.Verified {
		t.Fatal(v)
	}
}
