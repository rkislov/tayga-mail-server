// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"strconv"
	"strings"

	"github.com/tayga/tms/internal/storage"
)

// A Sync can contain several collections. Keep their results separate from the
// single representative error shown in the request-history view.
type easSyncResult struct {
	role, id string
	failed   bool
}

// syncResults is the only bridge from request metadata to the history queue's
// incident tracker. Keep labels from server enums, and hash stream identity
// before enqueueing. Do not retain wire folder IDs, handles, UAs or sync tokens.
func syncResults(t *requestTrace, e DiagnosticEvent, agent string) []storage.FlowSyncResult {
	if e.Code == "request_cancelled" || e.HTTP < 200 || (e.HTTP >= 300 && e.HTTP < 400) {
		return nil
	}
	client := e.Device
	if client == "" {
		client = e.Client
	}
	var results []storage.FlowSyncResult
	add := func(command, role, id string, failed bool) {
		if client == "" {
			client = digest(boundedLog(agent))
		}
		if id == "" {
			id = role
		}
		key := digest(strings.Join([]string{t.User, e.Protocol, client, command, id}, "\x00"))
		// One failed request counts once, even with repeated ROPs on one
		// folder. A success in that same request cannot hide a failure.
		for i, r := range results {
			if r.Key == key {
				results[i].Failed = r.Failed || failed
				return
			}
		}
		results = append(results, storage.FlowSyncResult{Key: key, Protocol: e.Protocol, Client: e.Client, Command: command, Folder: role, Failed: failed})
	}
	switch e.Protocol {
	case "ews":
		if e.Command != "SyncFolderItems" && e.Command != "SyncFolderHierarchy" {
			return nil
		}
		// Ignore unsupported optional Exchange containers, including the
		// separate online archive. Archive in the primary mailbox is real.
		_, optional := ewsSystemFolders[e.Folder]
		if e.Folder == "archivemsgfolderroot" || (optional && e.Folder != "tasks" && e.Folder != "todosearch") {
			return nil
		}
		id := t.collectionID
		if id == "" {
			id = t.Folders
		}
		add(e.Command, e.Folder, id, e.Code != "")
	case "activesync":
		// Blocked devices and provisioning redirects do not start a sync.
		if e.Device == "" || (e.Command != "Sync" && e.Command != "FolderSync") || e.HTTP == 403 || e.HTTP == 449 {
			return nil
		}
		if len(t.easCollections) == 0 || t.Result == "command_failed" {
			add(e.Command, e.Folder, t.collectionID, e.Code != "")
			break
		}
		transportFailed := e.HTTP >= 400 || t.Result == "response_write_failed"
		for _, c := range t.easCollections {
			add(e.Command, c.role, c.id, transportFailed || c.failed)
		}
	case "mapi-http":
		if e.Command != "Execute" {
			return nil
		}
		failed := e.HTTP >= 400 || t.Result != "" || (t.MAPIPayloadStatus != "" && t.MAPIPayloadStatus != "0x00000000")
		for i, op := range t.MAPIOperations {
			id, code, ok := strings.Cut(op, ":")
			n, err := strconv.ParseUint(id, 0, 8)
			if !ok || err != nil {
				continue
			}
			switch byte(n) {
			case ropFastTransferGetBuffer, ropSyncConfigure, ropSyncStateBegin, ropSyncStateContinue, ropSyncStateEnd,
				ropSyncGetTransferState, ropSyncOpenCollector, ropSyncImportMessage, ropSyncImportHierarchy,
				ropSyncImportRead, ropSyncImportDeletes, ropSyncImportMove:
			default:
				continue
			}
			if code == "0x80040801" {
				continue // SYNC_E_IGNORE acknowledges a replay.
			}
			role, folder := t.mapiRoles[i], ""
			if fid := t.mapiFolders[i]; fid != 0 {
				folder = strconv.FormatUint(fid, 16)
			}
			add(diagnosticROPNames[byte(n)], role, folder, failed || code != "0x00000000")
		}
	}
	return results
}
