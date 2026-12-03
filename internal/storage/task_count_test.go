package storage_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestTaskCountPreservesFlagReconciliationAndVisibility(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			ctx := context.Background()
			var st storage.Driver
			if driver == "postgres" {
				st, _ = postgresfixture.Open(t)
			} else {
				var e error
				st, e = storage.Open(ctx, config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "task-count.db")}})
				if e != nil {
					t.Fatal(e)
				}
				defer st.Close()
			}
			tenant, e := st.CreateTenant(ctx, "tasks")
			if e != nil {
				t.Fatal(e)
			}
			domain, e := st.CreateDomain(ctx, tenant.ID, "tasks.test")
			if e != nil {
				t.Fatal(e)
			}
			var users []*storage.User
			for _, name := range []string{"owner", "assignee", "unrelated"} {
				u, e := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: name + "@tasks.test", LocalPart: name, Enabled: true})
				if e != nil {
					t.Fatal(e)
				}
				users = append(users, u)
			}
			owner, assignee := users[0], users[1]
			counter := st.(storage.TaskCountReader)
			check := func() {
				t.Helper()
				for _, u := range users {
					n, e := counter.CountTasks(ctx, u.ID)
					if e != nil {
						t.Fatal(e)
					}
					all, e := st.ListTasks(ctx, u.ID)
					if e != nil || n != len(all) {
						t.Fatalf("visibility %s: count=%d list=%d err=%v", u.Email, n, len(all), e)
					}
				}
			}
			box, e := st.EnsureMailbox(ctx, owner.ID, "INBOX", "")
			if e != nil {
				t.Fatal(e)
			}
			msg, e := st.InsertMessage(ctx, &storage.Message{MailboxID: box.ID, UID: 1, FilePath: "synthetic", Subject: "Flag task"})
			if e != nil {
				t.Fatal(e)
			}
			setRawFlag := func(flags string) {
				t.Helper()
				q := `UPDATE messages SET flags=? WHERE id=?`
				if driver == "postgres" {
					q = `UPDATE messages SET flags=$1 WHERE id=$2`
				}
				if _, e := st.DB().ExecContext(ctx, q, flags, msg.ID); e != nil {
					t.Fatal(e)
				}
			}
			// Legacy/import writes must still create tasks on the first read.
			setRawFlag(`\Flagged`)
			check()
			get := func() *storage.Task {
				t.Helper()
				v, e := st.GetTask(ctx, owner.ID, "mailtask:"+msg.ID)
				if e != nil {
					t.Fatal(e)
				}
				return v
			}
			before := get()
			check()
			after := get()
			if after.Revision != before.Revision {
				t.Fatal("unchanged read changed task revision")
			}
			setRawFlag("")
			check()
			completed := get()
			if !completed.Completed || completed.CompletedAt == "" {
				t.Fatal("clearing a legacy flag did not complete task")
			}
			check()
			if get().CompletedAt != completed.CompletedAt {
				t.Fatal("completion timestamp changed on read")
			}
			setRawFlag(`\Flagged`)
			check()
			if get().Completed {
				t.Fatal("reflag did not reopen original task")
			}
			assigned := &storage.Task{Title: "Delegated", AssigneeID: assignee.ID}
			if e = st.SaveTask(ctx, owner.ID, assigned); e != nil {
				t.Fatal(e)
			}
			check()
			if n, e := counter.CountTasks(ctx, assignee.ID); e != nil || n != 1 {
				t.Fatalf("pending assignment not counted: %d %v", n, e)
			}
			if _, e = st.AssignTask(ctx, assignee.ID, assigned.ID, "accept", "", assigned.Revision); e != nil {
				t.Fatal(e)
			}
			check()
			if e = st.UpdateUserEnabled(ctx, owner.ID, false); e != nil {
				t.Fatal(e)
			}
			check()
			if n, e := counter.CountTasks(ctx, assignee.ID); e != nil || n != 0 {
				t.Fatalf("disabled author remained visible: %d %v", n, e)
			}
			if e = st.UpdateUserEnabled(ctx, owner.ID, true); e != nil {
				t.Fatal(e)
			}
			check()
			if e = st.DeleteMessage(ctx, msg.ID); e != nil {
				t.Fatal(e)
			}
			check()
			if n, e := counter.CountTasks(ctx, users[2].ID); e != nil || n != 0 {
				t.Fatal("unrelated user's tasks leaked")
			}
		})
	}
}

func TestTaskCountWaitsForConcurrentPostgresEdit(t *testing.T) {
	st, _ := postgresfixture.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	tenant, e := st.CreateTenant(ctx, "locking")
	if e != nil {
		t.Fatal(e)
	}
	domain, e := st.CreateDomain(ctx, tenant.ID, "locking.test")
	if e != nil {
		t.Fatal(e)
	}
	u, e := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: "u@locking.test", LocalPart: "u", Enabled: true})
	if e != nil {
		t.Fatal(e)
	}
	box, e := st.EnsureMailbox(ctx, u.ID, "INBOX", "")
	if e != nil {
		t.Fatal(e)
	}
	msg, e := st.InsertMessage(ctx, &storage.Message{MailboxID: box.ID, UID: 1, FilePath: "synthetic", Flags: `\Flagged`})
	if e != nil {
		t.Fatal(e)
	}
	taskID := "mailtask:" + msg.ID
	if n, err := st.(storage.TaskCountReader).CountTasks(ctx, u.ID); err != nil || n != 1 {
		t.Fatalf("initial flagged task was not reconciled: %d %v", n, err)
	}
	tx, e := st.DB().BeginTx(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	var pid int
	if e = tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); e != nil {
		t.Fatal(e)
	}
	// Simulate an import/concurrent editor holding a changed task row. A read
	// must wait for that row, then reconcile its committed state, not reuse an
	// earlier completed=false observation to skip it.
	changed, e := tx.ExecContext(ctx, `UPDATE tasks SET completed=TRUE,status='Completed',percent_complete=100,completed_at='2026-12-01T10:00:00Z' WHERE id=$1`, taskID)
	if e != nil {
		t.Fatal(e)
	}
	if n, err := changed.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("concurrent edit did not lock an existing task: %d %v", n, err)
	}
	type result struct {
		count int
		err   error
	}
	done := make(chan result, 1)
	go func() { n, e := st.(storage.TaskCountReader).CountTasks(ctx, u.ID); done <- result{n, e} }()
	blocked := false
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case r := <-done:
			t.Fatalf("count bypassed concurrent task lock: %+v", r)
		default:
		}
		if e = st.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked); e != nil {
			t.Fatal(e)
		}
		if blocked {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !blocked {
		t.Fatal("count did not wait for held task row")
	}
	if e = tx.Commit(); e != nil {
		t.Fatal(e)
	}
	select {
	case r := <-done:
		if r.err != nil || r.count != 1 {
			t.Fatalf("count failed after release: %+v", r)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	task, e := st.GetTask(ctx, u.ID, taskID)
	if e != nil || task.Completed || task.CompletedAt != "" {
		t.Fatalf("committed edit was not reconciled: %+v %v", task, e)
	}
}
