// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

func TestDiagnosticProtocolResults(t *testing.T) {
	for _, tc := range []struct {
		proto                 string
		trace                 requestTrace
		code, role, operation string
		synced                bool
	}{
		{"ews", requestTrace{Command: "SyncFolderItems", Folders: "ews-system:u:tasks", User: "u"}, "", "tasks", "", true},
		{"ews", requestTrace{Command: "SyncFolderItems", Folders: "private-folder", Result: "ErrorInvalidSyncStateData"}, "ErrorInvalidSyncStateData", "folder", "", false},
		{"ews", requestTrace{Command: "GetFolder", Folders: "inbox,calendar", EWSFolderErrors: []string{"calendar:ErrorFolderNotFound"}}, "ErrorFolderNotFound", "calendar", "", false},
		{"mapi-http", requestTrace{Command: "Execute", MAPIOperations: []string{"0x02:0x00000000", "0x73:0x80040102", "0x4e:0x00000000"}, mapiRoles: map[int]string{0: "inbox", 1: "default_tasks"}}, "0x80040102", "default_tasks", "RopSynchronizationImportHierarchyChange", false},
		{"mapi-http", requestTrace{Command: "Execute", MAPIOperations: []string{"0x4e:0x00000000", "0x01"}, mapiRoles: map[int]string{0: "inbox"}}, "", "inbox", "RopFastTransferSourceGetBuffer", true},
		{"mapi-http", requestTrace{Command: "Execute", MAPIPayloadStatus: "0x8004010f"}, "0x8004010f", "", "", false},
		{"activesync", requestTrace{Command: "SendMail", Result: "compose_accepted"}, "", "", "", false},
		{"activesync", requestTrace{Command: "Sync", Result: "calendar_Add_failed: private-details", deviceRow: "device"}, "calendar_write_failed", "", "", false},
		{"activesync", requestTrace{Command: "Sync", deviceRow: "device", easCode: "EAS 8"}, "EAS 8", "", "", false},
	} {
		e, synced := diagnosticResult(&tc.trace, tc.proto, 200)
		if e.Code != tc.code || e.Folder != tc.role || e.Operation != tc.operation || synced != tc.synced {
			t.Errorf("%s: %+v sync=%t", tc.proto, e, synced)
		}
	}
	for _, tc := range []struct{ command, xml, code string }{
		{"Sync", "<Status>1</Status><Status>8</Status>", "EAS 8"},
		{"Sync", "<Status>private-raw</Status>", ""},
		{"Ping", "<Status>2</Status>", ""},
		{"MoveItems", "<Status>3</Status>", ""},
		{"MoveItems", "<Status>1</Status>", "EAS 1"},
	} {
		if got := easDiagnosticStatus(tc.command, tc.xml); got != tc.code {
			t.Errorf("%s: got %q", tc.command, got)
		}
	}
}

func TestDiagnosticHistoryIsolationAndBounds(t *testing.T) {
	ctx, st, u, _, dev, _ := syncFixture(t)
	d := &Diagnostics{}
	end := d.watchEWS(u.ID)
	endOther := d.watchEWS("other")
	d.record(&requestTrace{User: u.ID, Command: "SyncFolderItems", Folders: "inbox"}, "ews", "sync", "", 200, time.Now())
	d.record(&requestTrace{User: u.ID, Command: "GetFolder", Result: "ErrorAccessDenied"}, "ews", "failure", "", 200, time.Now())
	for i := range diagnosticEvents + 2 {
		d.record(&requestTrace{User: u.ID, Command: "private-query", Folders: "private-folder"}, "ews", strconv.Itoa(i), "private-agent", 200, time.Now())
	}
	snap, err := d.Snapshot(ctx, st, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Devices) != 1 || snap.Devices[0].ID != dev.ID || snap.EWSStreams != 1 || len(snap.Events) != diagnosticEvents || snap.Events[0].RequestID != strconv.Itoa(diagnosticEvents+1) || snap.LastFailure == nil || snap.LastFailure.RequestID != "failure" || snap.LastSync["ews"].RequestID != "sync" {
		t.Fatal("missing or misordered diagnostic data")
	}
	raw, err := json.Marshal(snap)
	if err != nil || strings.Contains(string(raw), "private-") {
		t.Fatal("private fields visible")
	}
	end()
	endOther()
	if len(d.streams) != 0 {
		t.Fatal("stream count leak")
	}
	h := d.users[u.ID].Value.(*diagnosticHistory)
	old := time.Now().Add(-25 * time.Hour)
	h.lastFailure.At = old
	h.lastSync["ews"] = DiagnosticEvent{At: old}
	for i := range h.events {
		h.events[i].At = old
	}
	snap, err = d.Snapshot(ctx, st, u.ID)
	if err != nil || len(snap.Events) != 0 || snap.LastFailure != nil || len(snap.LastSync) != 0 {
		t.Fatal("expired rows visible")
	}
	for i := range diagnosticUsers {
		d.record(&requestTrace{User: strconv.Itoa(i)}, "ews", "r", "", 200, time.Now())
	}
	if len(d.users) != diagnosticUsers || d.users[u.ID] != nil || d.recent.Len() != diagnosticUsers {
		t.Fatal("eviction failed")
	}
}

type diagnosticStore struct{ storage.Driver }

func (diagnosticStore) FlowSyncOverview(context.Context, string) (storage.FlowSyncOverview, error) {
	return storage.FlowSyncOverview{}, nil
}

func TestDiagnosticConcurrentStreams(t *testing.T) {
	d := &Diagnostics{mapi: &mapiHTTP{sessions: map[string]*mapiSession{
		"own":     {user: "u", endpoint: mapiMailboxPath, expires: time.Now().Add(time.Hour), waitCancel: func() {}, notifications: mapiNotifications{registrations: map[uint32]*mapiNotificationRegistration{5: {}}}},
		"other":   {user: "other", endpoint: mapiMailboxPath, expires: time.Now().Add(time.Hour)},
		"expired": {user: "u", endpoint: mapiMailboxPath, expires: time.Now().Add(-time.Hour)},
		"address": {user: "u", endpoint: mapiAddressPath, expires: time.Now().Add(time.Hour)},
	}}}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for range 120 {
				end := d.watchEWS("u")
				d.record(&requestTrace{User: "u", Command: "GetStreamingEvents", EWSStreamRecovered: true}, "ews", strconv.Itoa(i), "", 200, time.Now())
				s, err := d.Snapshot(t.Context(), diagnosticStore{}, "u")
				if err != nil || s.MAPISessions != 1 || s.MAPIWaits != 1 || s.MAPIRegistrations != 1 || s.EWSStreams < 1 || len(s.Events) == 0 || !s.Events[0].Recovered {
					t.Error("wrong snapshot")
				}
				end()
			}
		})
	}
	wg.Wait()
}

func TestDiagnosticMailboxLookup(t *testing.T) {
	ctx, st, u, _, _, _ := syncFixture(t)
	d := &Diagnostics{}
	trash, err := st.EnsureMailbox(ctx, u.ID, "Trash", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	private, err := st.EnsureMailbox(ctx, u.ID, "private-name", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d.record(&requestTrace{User: u.ID, Command: "SyncFolderItems", Folders: trash.ID}, "ews", "first", "", 200, time.Now())
	d.record(&requestTrace{User: u.ID, Command: "Sync", deviceRow: "test", collection: "mail", collectionID: private.ID, easCode: "EAS 4"}, "activesync", "second", "", 200, time.Now())
	s, err := d.Snapshot(ctx, st, u.ID)
	if err != nil || s.LastSync["ews"].Folder != "deleteditems" || s.Events[1].Folder != "deleteditems" || s.LastFailure.Folder != "mail" {
		t.Fatalf("mailbox lookup: %+v %v", s, err)
	}
	raw, err := json.Marshal(s)
	if err != nil || strings.Contains(string(raw), "private-name") || strings.Contains(string(raw), private.ID) || strings.Contains(string(raw), trash.ID) {
		t.Fatal("mailbox metadata leaked")
	}
}

func TestDiagnosticSyncBatchPicksFailedCollection(t *testing.T) {
	ctx, st, u, h, dev, contacts := syncFixture(t)
	d := &Diagnostics{}
	trace := &requestTrace{User: u.ID, Command: "Sync", diagnostics: d, deviceRow: dev.ID}
	ctx = context.WithValue(ctx, traceKey{}, trace)
	calendar, err := st.GetCalendarByName(ctx, u.ID, "default")
	if err != nil {
		t.Fatal(err)
	}
	body := `<Sync><Collections><Collection><SyncKey>invalid</SyncKey><CollectionId>` + calendar.ID + `</CollectionId></Collection><Collection><SyncKey>0</SyncKey><CollectionId>` + contacts + `</CollectionId></Collection></Collections></Sync>`
	if _, err := h.syncCollections(ctx, u, dev, []byte(body)); err != nil {
		t.Fatal(err)
	}
	event, ok := diagnosticResult(trace, "activesync", 200)
	if ok || event.Code != "EAS 3" || event.Folder != "calendar" {
		t.Fatalf("wrong collection %+v", event)
	}
}

func TestDiagnosticManifestsDistinguishEmptyFromError(t *testing.T) {
	for _, requested := range []bool{false, true} {
		tr := &requestTrace{Command: "GetAppManifests", AppManifestRequested: &requested}
		e, sync := diagnosticResult(tr, "ews", 200)
		if sync || e.AppManifestRequested == nil || *e.AppManifestRequested != requested || e.AppManifestCount == nil || *e.AppManifestCount != 0 {
			t.Fatalf("missing empty result %+v", e)
		}
		tr.Result = "ErrorInvalidRequest"
		if failed, _ := diagnosticResult(tr, "ews", 200); failed.AppManifestCount != nil {
			t.Fatal("failed response reported as empty")
		}
	}
}
