// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

func TestDiagnosticSyncIncidents(t *testing.T) {
	ctx, st, u, eas, _, contacts := syncFixture(t)
	inbox, err := st.EnsureMailbox(ctx, u.ID, "INBOX", "")
	if err != nil {
		t.Fatal(err)
	}
	archive, err := st.EnsureMailbox(ctx, u.ID, "Archive", "")
	if err != nil {
		t.Fatal(err)
	}
	calendar, err := st.GetCalendarByName(ctx, u.ID, "default")
	if err != nil {
		t.Fatal(err)
	}
	d := &Diagnostics{writer: &diagnosticWriter{started: time.Now().UTC()}}
	check := func(expected ...string) {
		t.Helper()
		if err := d.flushHistory(ctx, d.writer, st); err != nil {
			t.Fatal(err)
		}
		incidents, err := st.(*storage.Store).SyncIncidents(ctx)
		if err != nil || len(incidents) != len(expected) {
			t.Fatalf("expected %v, got %+v err=%v", expected, incidents, err)
		}
		got := map[string]bool{}
		for _, i := range incidents {
			if i.Failures != 3 || len(i.Key) != 64 {
				t.Fatalf("unexpected incident %+v", i)
			}
			got[i.Command+"/"+i.Folder] = true
		}
		for _, name := range expected {
			if !got[name] {
				t.Fatalf("missing %s: %+v", name, incidents)
			}
		}
		raw, _ := json.Marshal(incidents)
		for _, s := range []string{"private-", contacts, calendar.ID, inbox.ID, archive.ID} {
			if strings.Contains(string(raw), s) {
				t.Fatal("private details in incident")
			}
		}
	}

	// Exercise the real protocol handlers with the authenticated fixture user.
	ews := &ewsHandler{store: st, ms: eas.ms}
	call := func(proto, path, client, body, want string) {
		t.Helper()
		handler := d.logRequests(slog.New(slog.NewTextHandler(io.Discard, nil)), proto, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			traceRequest(r).User = u.ID
			r = r.WithContext(withUser(r.Context(), u))
			if proto == "ews" {
				ews.ServeHTTP(w, r)
			} else {
				eas.ServeHTTP(w, r)
			}
		}))
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("User-Agent", client+" private-agent")
		r.Header.Set("Content-Type", "text/xml")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("status=%d, expected %s, got %s", w.Code, want, w.Body.String())
		}
	}
	items := func(ref, state string) string {
		return `<SyncFolderItems><SyncFolderId>` + ref + `</SyncFolderId><SyncState>` + state + `</SyncState></SyncFolderItems>`
	}
	for range 3 {
		call("ews", "/", "MacOutlook", items(`<DistinguishedFolderId Id="inbox"/>`, "private-invalid"), "ErrorInvalidSyncStateData")
		call("ews", "/", "MacOutlook", `<GetFolder><FolderIds><DistinguishedFolderId Id="inbox"/></FolderIds></GetFolder>`, "NoError")
		call("ews", "/", "MacOutlook", items(`<FolderId Id="`+archive.ID+`"/>`, ""), "NoError")
		call("ews", "/", "Thunderbird", items(`<FolderId Id="`+inbox.ID+`"/>`, ""), "NoError")
		call("ews", "/", "MacOutlook", `<SyncFolderHierarchy><SyncState>private-invalid</SyncState></SyncFolderHierarchy>`, "ErrorInvalidSyncStateData")
	}
	check("SyncFolderItems/inbox", "SyncFolderHierarchy/")
	// A restart and a change from the distinguished name to the real folder
	// UUID must preserve the identity of this stream.
	d = &Diagnostics{writer: &diagnosticWriter{started: time.Now().UTC()}}
	call("ews", "/", "MacOutlook", items(`<FolderId Id="`+inbox.ID+`"/>`, ""), "NoError")
	check("SyncFolderHierarchy/")
	call("ews", "/", "MacOutlook", `<SyncFolderHierarchy/>`, "NoError")
	check()

	syncBody := func(first, second string) string {
		return `<Sync><Collections><Collection><SyncKey>` + first + `</SyncKey><CollectionId>` + calendar.ID + `</CollectionId></Collection><Collection><SyncKey>` + second + `</SyncKey><CollectionId>` + contacts + `</CollectionId></Collection></Collections></Sync>`
	}
	for range 3 {
		call("activesync", "/?Cmd=Sync&DeviceId=private-1", "iPhone", syncBody("bad", "bad"), "<Status>3</Status>")
		call("activesync", "/?Cmd=Sync&DeviceId=private-2", "iPhone", syncBody("0", "0"), "<Status>1</Status>")
		call("activesync", "/?Cmd=FolderSync&DeviceId=private-1", "iPhone", `<FolderSync><SyncKey>bad</SyncKey></FolderSync>`, "<Status>9</Status>")
	}
	check("Sync/calendar", "Sync/contacts", "FolderSync/")
	call("activesync", "/?Cmd=Sync&DeviceId=private-1", "iPhone", syncBody("0", "0"), "<Status>1</Status>")
	check("FolderSync/")
	call("activesync", "/?Cmd=FolderSync&DeviceId=private-1", "iPhone", `<FolderSync><SyncKey>0</SyncKey></FolderSync>`, "<Status>1</Status>")
	check()
}

func TestDiagnosticSyncROPs(t *testing.T) {
	ctx, st, u, _, _, _ := syncFixture(t)
	d := &Diagnostics{writer: &diagnosticWriter{started: time.Now().UTC()}}
	record := func(proto string, trace requestTrace) {
		trace.User = u.ID
		d.record(&trace, proto, storage.NewID(), "Outlook private-agent", 200, time.Now())
	}
	check := func(n int) {
		t.Helper()
		if err := d.flushHistory(ctx, d.writer, st); err != nil {
			t.Fatal(err)
		}
		incidents, err := st.(*storage.Store).SyncIncidents(ctx)
		if err != nil || len(incidents) != n || n != 0 && (incidents[0].Failures != 3 || incidents[0].Command != "RopFastTransferSourceGetBuffer") {
			t.Fatalf("unexpected incidents %+v,err=%v", incidents, err)
		}
	}
	for i := range 3 {
		record("mapi-http", requestTrace{Command: "NotificationWait", Result: "mapi_status_10"})
		record("ews", requestTrace{Command: "GetFolder", Result: "ErrorFolderNotFound"})
		record("ews", requestTrace{Command: "SyncFolderItems", Folders: "archivemsgfolderroot", Result: "ErrorFolderNotFound"})
		record("activesync", requestTrace{Command: "Ping", deviceRow: "d", easCode: "EAS 8"})
		// An optional ROP error precedes two failures and a success on a
		// different folder sharing the same display role.
		record("mapi-http", requestTrace{Command: "Execute",
			MAPIOperations: []string{"0x02:0x80040102", "0x4e:0x80004005", "0x4e:0x80004005", "0x4e:0x00000000", "0x72:0x80040801"},
			mapiRoles:      map[int]string{1: "folder", 2: "folder", 3: "folder"}, mapiFolders: map[int]uint64{1: 21, 2: 21, 3: 22}})
		if i < 2 {
			check(0)
		}
	}
	check(1)
	record("mapi-http", requestTrace{Command: "Execute", MAPIOperations: []string{"0x70:0x00000000"}, mapiRoles: map[int]string{0: "folder"}, mapiFolders: map[int]uint64{0: 21}})
	check(1)
	record("mapi-http", requestTrace{Command: "Execute", MAPIOperations: []string{"0x4e:0x00000000"}, mapiRoles: map[int]string{0: "folder"}, mapiFolders: map[int]uint64{0: 21}})
	check(0)
}

func TestDiagnosticSyncTransportFailures(t *testing.T) {
	for _, tc := range []struct {
		protocol string
		status   int
		trace    requestTrace
	}{
		{"ews", 500, requestTrace{Command: "SyncFolderHierarchy"}},
		{"activesync", 500, requestTrace{Command: "Sync", deviceRow: "device", collectionID: "private-collection"}},
		{"mapi-http", 200, requestTrace{Command: "Execute", MAPIPayloadStatus: "0x80004005", MAPIOperations: []string{"0x73:0x00000000"}}},
		{"mapi-http", 200, requestTrace{Command: "Execute", MAPIOperations: []string{"0x70:0x80004005"}}},
	} {
		e, _ := diagnosticResult(&tc.trace, tc.protocol, tc.status)
		result := syncResults(&tc.trace, e, "private-agent")
		if len(result) != 1 || !result[0].Failed {
			t.Errorf("%s: lost failure %+v", tc.protocol, result)
		}
	}
}
