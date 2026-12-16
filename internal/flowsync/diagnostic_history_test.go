// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

func TestDiagnosticHistoryAcrossBursts(t *testing.T) {
	ctx, st, u, _, _, _ := syncFixture(t)
	trash, err := st.EnsureMailbox(ctx, u.ID, "Trash", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	old := &Diagnostics{}
	stop := old.StartHistory(st, slog.Default())
	old.record(&requestTrace{User: u.ID, Command: "SyncFolderItems", Folders: trash.ID}, "ews", "sync", "MacOutlook/16 private-details", 200, time.Now())
	old.record(&requestTrace{User: u.ID, Command: "GetStreamingEvents", Result: "ErrorSubscriptionNotFound"}, "ews", "failure", "", 200, time.Now())
	for i := range 160 {
		old.record(&requestTrace{User: u.ID, Command: "GetItem", Folders: "private-folder"}, "ews", "old"+strconv.Itoa(i), "", 200, time.Now())
	}
	stop()
	current := &Diagnostics{}
	stop = current.StartHistory(st, slog.Default())
	defer stop()
	for i := range 200 {
		current.record(&requestTrace{User: u.ID, Command: "GetFolder"}, "ews", "new"+strconv.Itoa(i), "", 200, time.Now())
	}
	s, err := current.Snapshot(ctx, st, u.ID)
	if err != nil || s.HistoryIncomplete || len(s.Events) != 2*diagnosticEvents {
		t.Fatalf("events=%d incomplete=%v err=%v", len(s.Events), s.HistoryIncomplete, err)
	}
	for i, e := range s.Events {
		if e.BeforeStart != (i >= diagnosticEvents) || (i > 0 && e.At.After(s.Events[i-1].At)) {
			t.Fatalf("misordered event %d: %+v", i, e)
		}
	}
	if s.LastFailure == nil || !s.LastFailure.BeforeStart || s.LastFailure.RequestID != "failure" || s.LastSync["ews"].Folder != "deleteditems" || !s.LastSync["ews"].BeforeStart {
		t.Fatal("lost error or folder role after restart")
	}
	data, err := json.Marshal(s)
	if err != nil || strings.Contains(string(data), trash.ID) || strings.Contains(string(data), "private-") {
		t.Fatal("private fields visible")
	}
	stop()
	rows, err := st.ReadFlowDiagnostics(ctx, u.ID, time.Unix(0, 0))
	if err != nil || len(rows) != 2*diagnosticEvents+2 {
		t.Fatalf("retention: %d %v", len(rows), err)
	}
	for _, row := range rows {
		if strings.Contains(row.Details, "private-") {
			t.Fatal("stored raw input")
		}
	}
}

type diagnosticUnavailable struct{ storage.Driver }

func (diagnosticUnavailable) WriteFlowDiagnostics(context.Context, []storage.FlowDiagnostic, time.Time) error {
	return errors.New("no connection")
}
func (diagnosticUnavailable) ReadFlowDiagnostics(context.Context, string, time.Time) ([]storage.FlowDiagnostic, error) {
	return nil, errors.New("no connection")
}

func TestDiagnosticHistoryRetryAndExpiry(t *testing.T) {
	ctx, st, u, _, _, _ := syncFixture(t)
	started := time.Now().UTC()
	w := &diagnosticWriter{started: started}
	d := &Diagnostics{writer: w}
	d.record(&requestTrace{User: u.ID, Command: "GetItem"}, "ews", "live", "", 200, time.Now())
	d.record(&requestTrace{User: "deleted", Command: "GetItem"}, "ews", "gone", "", 200, time.Now())
	broken := diagnosticUnavailable{st}
	if err := d.flushHistory(ctx, w, broken); err == nil || len(w.pending) != 2 {
		t.Fatal("lost a failed batch")
	}
	s, err := d.Snapshot(ctx, broken, u.ID)
	if err != nil || !s.HistoryIncomplete || len(s.Events) != 1 {
		t.Fatal("live history not available")
	}
	if err := d.flushHistory(ctx, w, st); err != nil || len(w.pending) != 0 {
		t.Fatal("retry failed", err)
	}
	s, err = d.Snapshot(ctx, st, u.ID)
	if err != nil || s.HistoryIncomplete || len(s.Events) != 1 {
		t.Fatal("duplicate live and persisted rows")
	}
	rows, err := st.ReadFlowDiagnostics(ctx, u.ID, started)
	if err != nil || len(rows) != 1 {
		t.Fatal("missing row", err)
	}
	expired := rows[0]
	expired.At = started.Add(-25 * time.Hour)
	expired.RequestID = "expired"
	if err := st.WriteFlowDiagnostics(ctx, []storage.FlowDiagnostic{rows[0], expired}, started); err != nil {
		t.Fatal(err)
	}
	if rows, err := st.ReadFlowDiagnostics(ctx, u.ID, started.Add(-24*time.Hour)); err != nil || len(rows) != 1 {
		t.Fatal("expired rows visible", err)
	}
	if err := st.PurgeFlowDiagnostics(ctx, started.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if rows, err := st.ReadFlowDiagnostics(ctx, u.ID, started.Add(-48*time.Hour)); err != nil || len(rows) != 1 {
		t.Fatal("cleanup failed", err)
	}
	if err := st.DeleteUser(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if rows, err := st.ReadFlowDiagnostics(ctx, u.ID, started); err != nil || len(rows) != 0 {
		t.Fatal("deleted user's diagnostics retained", err)
	}
}

func TestDiagnosticHistoryConcurrentShutdown(t *testing.T) {
	ctx, st, u, _, _, _ := syncFixture(t)
	d := &Diagnostics{}
	stop := d.StartHistory(st, slog.Default())
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			for range 120 {
				d.record(&requestTrace{User: u.ID, Command: "GetFolder"}, "ews", storage.NewID(), "", 200, time.Now())
			}
		})
	}
	wg.Wait()
	wg.Go(stop)
	wg.Go(func() {
		for range 50 {
			d.record(&requestTrace{User: u.ID, Command: "GetFolder"}, "ews", storage.NewID(), "", 200, time.Now())
		}
	})
	wg.Wait()
	rows, err := st.ReadFlowDiagnostics(ctx, u.ID, time.Now().Add(-time.Hour))
	if err != nil || len(rows) != diagnosticEvents {
		t.Fatalf("shutdown left %d records: %v", len(rows), err)
	}
}
