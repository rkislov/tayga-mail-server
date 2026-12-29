// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"container/list"
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/storage"
)

// Diagnostics belongs to one server. Recording never performs database I/O or
// stores HTTP requests, response bodies, session handles or full user agents.
type Diagnostics struct {
	mu      sync.Mutex
	enabled bool
	mapi    *mapiHTTP
	streams map[string]int
	recent  list.List
	users   map[string]*list.Element
	writer  *diagnosticWriter
}

const (
	diagnosticUsers  = 512
	diagnosticEvents = storage.FlowDiagnosticLimit
	diagnosticWindow = 24 * time.Hour
)

type diagnosticHistory struct {
	user        string
	events      [diagnosticEvents]DiagnosticEvent
	next        int
	lastSync    map[string]DiagnosticEvent
	lastFailure *DiagnosticEvent
}

type DiagnosticEvent struct {
	AppManifestRequested *bool     `json:"app_manifest_requested,omitempty"`
	AppManifestCount     *int      `json:"app_manifest_count,omitempty"`
	mailbox              uuid.UUID // server-side lookup key, never exposed by the API
	At                   time.Time `json:"at"`
	RequestID            string    `json:"request_id"`
	Protocol             string    `json:"protocol"`
	Client               string    `json:"client"`
	Device               string    `json:"device,omitempty"`
	Command              string    `json:"command"`
	Folder               string    `json:"folder,omitempty"`
	Operation            string    `json:"operation,omitempty"`
	Code                 string    `json:"code,omitempty"`
	HTTP                 int       `json:"http"`
	Duration             int64     `json:"duration_ms"`
	Recovered            bool      `json:"recovered,omitempty"`
	NewMail              bool      `json:"new_mail,omitempty"`
	BeforeStart          bool      `json:"before_start,omitempty"`
	WaitDisconnected     bool      `json:"wait_disconnected,omitempty"`
	FolderRefresh        string    `json:"folder_refresh,omitempty"`
}

type DiagnosticSnapshot struct {
	storage.FlowSyncOverview
	StartedAt         *time.Time                 `json:"started_at,omitempty"`
	HistoryIncomplete bool                       `json:"history_incomplete,omitempty"`
	Enabled           bool                       `json:"enabled"`
	EWSStreams        int                        `json:"ews_streams"`
	MAPIEnabled       bool                       `json:"mapi_enabled"`
	MAPISessions      int                        `json:"mapi_sessions"`
	MAPIRegistrations int                        `json:"mapi_registrations"`
	MAPIWaits         int                        `json:"mapi_waits"`
	LastSync          map[string]DiagnosticEvent `json:"last_sync"`
	LastFailure       *DiagnosticEvent           `json:"last_failure,omitempty"`
	Events            []DiagnosticEvent          `json:"events"`
}

func (d *Diagnostics) watchEWS(user string) func() {
	d.mu.Lock()
	if d.streams == nil {
		d.streams = make(map[string]int)
	}
	d.streams[user]++
	d.mu.Unlock()
	return func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.streams[user]--
		if d.streams[user] == 0 {
			delete(d.streams, user)
		}
	}
}

func (d *Diagnostics) record(t *requestTrace, protocol, id, agent string, status int, start time.Time) {
	e, syncOp := diagnosticResult(t, protocol, status)
	e.RequestID = id
	e.Client = diagnosticClient(agent)
	results := syncResults(t, e, agent)
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	e.At = now.UTC()
	e.Duration = now.Sub(start).Milliseconds()
	if d.users == nil {
		d.users = make(map[string]*list.Element)
	}
	item := d.users[t.User]
	if item == nil {
		if len(d.users) >= diagnosticUsers {
			old := d.recent.Remove(d.recent.Back()).(*diagnosticHistory)
			delete(d.users, old.user)
		}
		item = d.recent.PushFront(&diagnosticHistory{user: t.User, lastSync: make(map[string]DiagnosticEvent)})
		d.users[t.User] = item
	} else {
		d.recent.MoveToFront(item)
	}
	h := item.Value.(*diagnosticHistory)
	h.events[h.next] = e
	h.next = (h.next + 1) % diagnosticEvents
	if e.Code != "" {
		h.lastFailure = &e
	} else if syncOp {
		h.lastSync[protocol] = e
	}
	if d.writer != nil {
		d.writer.enqueue(t.User, e, syncOp, results)
	}
}

// Snapshot returns copies. Neither SQL nor the MAPI session lock is taken
// while holding the hot request-history lock.
func (d *Diagnostics) Snapshot(ctx context.Context, store storage.Driver, user string) (DiagnosticSnapshot, error) {
	overview, err := store.FlowSyncOverview(ctx, user)
	if err != nil {
		return DiagnosticSnapshot{}, err
	}
	out := DiagnosticSnapshot{FlowSyncOverview: overview, Events: []DiagnosticEvent{}, LastSync: make(map[string]DiagnosticEvent)}
	d.mu.Lock()
	now := time.Now()
	cutoff := now.Add(-diagnosticWindow)
	mapi := d.mapi
	if w := d.writer; w != nil {
		started := w.started
		out.StartedAt = &started
		out.HistoryIncomplete = w.unavailable || w.dropped.After(cutoff)
	}
	out.Enabled, out.EWSStreams, out.MAPIEnabled = d.enabled, d.streams[user], mapi != nil
	if item := d.users[user]; item != nil {
		h := item.Value.(*diagnosticHistory)
		for i := 1; i <= diagnosticEvents; i++ {
			event := h.events[(h.next+diagnosticEvents-i)%diagnosticEvents]
			if event.At.Before(cutoff) {
				break
			}
			out.Events = append(out.Events, event)
		}
		for p, e := range h.lastSync {
			if e.At.After(cutoff) {
				out.LastSync[p] = e
			}
		}
		if h.lastFailure != nil && h.lastFailure.At.After(cutoff) {
			e := *h.lastFailure
			out.LastFailure = &e
		}
	}
	d.mu.Unlock()
	if out.StartedAt != nil {
		out.mergeHistory(ctx, store, user, cutoff)
	}
	if err := out.resolveMailboxes(ctx, store, user); err != nil {
		return DiagnosticSnapshot{}, err
	}
	if mapi != nil {
		var notifications []*mapiNotifications
		mapi.mu.Lock()
		for _, session := range mapi.sessions {
			if session.user == user && session.endpoint == mapiMailboxPath && session.expires.After(now) {
				out.MAPISessions++
				notifications = append(notifications, &session.notifications)
				if session.waitCancel != nil {
					out.MAPIWaits++
				}
			}
		}
		mapi.mu.Unlock()
		for _, n := range notifications {
			n.mu.Lock()
			out.MAPIRegistrations += len(n.registrations)
			n.mu.Unlock()
		}
	}
	return out, nil
}

// Resolve IDs on admin reads only, against the selected user's mailboxes.
// No mailbox names, IDs or delegated owner details are sent to the browser.
func (s *DiagnosticSnapshot) resolveMailboxes(ctx context.Context, store storage.Driver, user string) error {
	var roles map[uuid.UUID]string
	resolve := func(e *DiagnosticEvent) error {
		if e == nil || e.mailbox == uuid.Nil {
			return nil
		}
		if roles == nil {
			boxes, err := store.ListMailboxes(ctx, user)
			if err != nil {
				return err
			}
			roles = make(map[uuid.UUID]string)
			for _, mb := range boxes {
				id, err := uuid.Parse(mb.ID)
				if err != nil {
					continue
				}
				role := storage.SystemMailboxRole(mb.Name)
				switch role {
				case "trash":
					role = "deleteditems"
				case "sent":
					role = "sentitems"
				case "junk":
					role = "junkemail"
				case "":
					role = ewsRecoveryFolderAlias(mb.Name)
				}
				if role != "" {
					roles[id] = role
				}
			}
		}
		if name := roles[e.mailbox]; name != "" {
			e.Folder = name
		}
		return nil
	}
	for i := range s.Events {
		if err := resolve(&s.Events[i]); err != nil {
			return err
		}
	}
	for key, e := range s.LastSync {
		if err := resolve(&e); err != nil {
			return err
		}
		s.LastSync[key] = e
	}
	return resolve(s.LastFailure)
}

func diagnosticClient(agent string) string {
	ua := strings.ToLower(boundedLog(agent))
	switch {
	case strings.Contains(ua, "macoutlook"), strings.Contains(ua, "outlook-mac"):
		return "Outlook Mac"
	case strings.Contains(ua, "outlook"):
		return "Outlook"
	case strings.Contains(ua, "thunderbird"):
		return "Thunderbird"
	case strings.Contains(ua, "iphone"):
		return "iPhone"
	case strings.Contains(ua, "ipad"):
		return "iPad"
	case strings.Contains(ua, "android"):
		return "Android"
	case strings.Contains(ua, "microsoft office"):
		return "Microsoft Office"
	}
	return ""
}

// Client-supplied folder references can contain arbitrary strings. Display
// only recognized mailbox roles, never arbitrary IDs or delegated addresses.
func diagnosticFolder(user, name string) string {
	name = strings.ToLower(strings.TrimPrefix(name, "ews-system:"+user+":"))
	if _, ok := ewsSystemFolders[name]; ok {
		return name
	}
	switch name {
	case "root", "msgfolderroot", "inbox", "drafts", "sentitems", "outbox", "deleteditems", "junkemail", "archive", "syncissues", "scheduled", "calendar", "contacts", "notes", "recoverableitemsroot", "recoverableitemsdeletions", "archivemsgfolderroot":
		return name
	case "":
		return ""
	}
	return "folder"
}

func diagnosticCommand(protocol, command string) string {
	switch protocol {
	case "ews":
		switch command {
		case "ServiceProbe", "GetUserAvailabilityRequest", "GetUserPhoto",
			"GetAppManifests", "InstallApp", "DisableApp", "UninstallApp", "GetAppMarketplaceUrl", "GetClientAccessToken",
			"GetDelegate", "AddDelegate", "UpdateDelegate", "RemoveDelegate",
			"GetUserOofSettingsRequest", "SetUserOofSettingsRequest", "GetInboxRules", "UpdateInboxRules",
			"ResolveNames", "FindPeople", "GetPersona", "GetRoomLists", "GetRooms", "ExpandDL",
			"Subscribe", "Unsubscribe", "GetStreamingEvents",
			"FindItem", "GetAttachment", "CreateAttachment", "DeleteAttachment", "GetItem",
			"SendItem", "CreateItem", "UpdateItem", "MoveItem", "DeleteItem",
			"SyncFolderHierarchy", "SyncFolderItems",
			"CreateFolder", "UpdateFolder", "DeleteFolder", "EmptyFolder", "MoveFolder", "GetFolder", "FindFolder":
			return command
		}
	case "activesync":
		for _, c := range []string{"SendMail", "SmartReply", "SmartForward", "ItemOperations", "Search", "ResolveRecipients", "MeetingResponse",
			"Settings", "FolderSync", "FolderCreate", "FolderDelete", "FolderUpdate", "Sync", "MoveItems", "Provision", "Ping", "GetItemEstimate"} {
			if strings.EqualFold(command, c) {
				return c
			}
		}
	case "mapi-http":
		if nspiRequestType(command) {
			return command
		}
		switch command {
		case "Bind", "Unbind", "Connect", "Disconnect", "Execute", "NotificationWait", "PING", "GetMailboxUrl", "GetAddressBookUrl", "DNToMId", "GetProps":
			return command
		}
	case "autodiscover":
		return "Autodiscover"
	}
	return "—"
}

var diagnosticROPNames = map[byte]string{
	ropLogon: "RopLogon", ropOpenFolder: "RopOpenFolder", ropCreateFolder: "RopCreateFolder",
	ropGetTransportFolder: "RopGetTransportFolder", ropCreateMessage: "RopCreateMessage", ropIDsFromNames: "RopGetPropertyIdsFromNames",
	ropGetHierarchyTable: "RopGetHierarchyTable", ropGetContentsTable: "RopGetContentsTable",
	ropGetProperties: "RopGetPropertiesSpecific", ropSetProperties: "RopSetProperties", ropGetAddressTypes: "RopGetAddressTypes",
	ropOpenStream: "RopOpenStream", ropWriteStream: "RopWriteStream", ropSetStreamSize: "RopSetStreamSize", ropCommitStream: "RopCommitStream",
	ropGetPermissionsTable: "RopGetPermissionsTable",
	ropModifyRecipients:    "RopModifyRecipients", ropSubmitMessage: "RopSubmitMessage", ropTransportSend: "RopTransportSend",
	ropRestrict: "RopRestrict", ropSortTable: "RopSortTable", ropQueryRows: "RopQueryRows", ropFindRow: "RopFindRow", ropExpandRow: "RopExpandRow", ropCollapseRow: "RopCollapseRow",
	ropRegisterNotification: "RopRegisterNotification", ropFastTransferGetBuffer: "RopFastTransferSourceGetBuffer",
	ropFastTransferCopyTo: "RopFastTransferSourceCopyTo",
	ropSyncConfigure:      "RopSynchronizationConfigure", ropSyncImportMessage: "RopSynchronizationImportMessageChange",
	ropSyncImportHierarchy: "RopSynchronizationImportHierarchyChange", ropSyncImportRead: "RopSynchronizationImportReadStateChanges",
	ropSyncImportMove: "RopSynchronizationImportMessageMove", ropSyncImportDeletes: "RopSynchronizationImportDeletes",
	ropSyncStateBegin: "RopSynchronizationUploadStateStreamBegin", ropSyncStateContinue: "RopSynchronizationUploadStateStreamContinue",
	ropSyncStateEnd:         "RopSynchronizationUploadStateStreamEnd",
	ropSyncGetTransferState: "RopSynchronizationGetTransferState", ropSyncOpenCollector: "RopSynchronizationOpenCollector",
}

// Record the input handle's role at the same index as its ROP. The final
// status may be updated by commitWrites after the whole batch is parsed.
func (t *requestTrace) setMAPIRole(role string, fid uint64) {
	if t.mapiRoles == nil {
		t.mapiRoles = make(map[int]string)
		t.mapiFolders = make(map[int]uint64)
	}
	t.mapiRoles[len(t.MAPIOperations)] = role
	t.mapiFolders[len(t.MAPIOperations)] = fid
}

func diagnosticResult(t *requestTrace, protocol string, status int) (DiagnosticEvent, bool) {
	e := DiagnosticEvent{Protocol: protocol, Command: diagnosticCommand(protocol, t.Command), Device: t.deviceRow, HTTP: status, Recovered: t.EWSStreamRecovered, NewMail: t.EWSStreamNewMail}
	syncOp := false
	switch protocol {
	case "ews":
		syncOp = e.Command == "SyncFolderItems" || e.Command == "SyncFolderHierarchy"
		e.FolderRefresh = t.EWSFolderRefresh
		if len(t.EWSFolderErrors) > 0 {
			folder, _, _ := strings.Cut(t.EWSFolderErrors[0], ":")
			e.Folder = diagnosticFolder(t.User, folder)
			e.Code = "ErrorFolderNotFound"
		} else if !strings.Contains(t.Folders, ",") {
			e.Folder = diagnosticFolder(t.User, t.Folders)
			if e.Folder == "folder" {
				e.mailbox, _ = uuid.Parse(t.Folders)
			}
			if (e.Folder == "folder" || e.Folder == "") && t.collection != "" {
				e.Folder = t.collection
			}
		}
	case "activesync":
		syncOp = t.deviceRow != "" && (e.Command == "Sync" || e.Command == "FolderSync")
		e.Code = t.easCode
		e.Folder = t.collection
		if e.Folder == "mail" {
			e.mailbox, _ = uuid.Parse(t.collectionID)
		}
	case "mapi-http":
		if t.MAPIPayloadStatus != "" && t.MAPIPayloadStatus != "0x00000000" {
			e.Code = t.MAPIPayloadStatus
		}
		for i, op := range t.MAPIOperations {
			id, code, _ := strings.Cut(op, ":")
			n, err := strconv.ParseUint(id, 0, 8)
			if err != nil {
				continue
			}
			name := diagnosticROPNames[byte(n)]
			if name == "" {
				name = "ROP " + id
			}
			if code != "" && code != "0x00000000" {
				e.Operation, e.Code, e.Folder = name, code, t.mapiRoles[i]
				break
			}
			if n == ropFastTransferGetBuffer || n == ropSyncImportMessage || n == ropSyncImportHierarchy || n == ropSyncImportRead || n == ropSyncImportDeletes || n == ropSyncImportMove {
				syncOp = true
				e.Operation, e.Folder = name, t.mapiRoles[i]
			} else if !syncOp && n != ropRelease {
				e.Operation, e.Folder = name, t.mapiRoles[i]
			}
		}
	}
	// Result is set by the server. Strip appended error descriptions, which
	// may include user data (notably calendar writeback).
	result, _, _ := strings.Cut(t.Result, ":")
	switch {
	case result == "", result == "compose_accepted", strings.HasPrefix(result, "meeting_response_ok_") && strings.HasSuffix(result, "_failed_0"):
	case protocol == "mapi-http" && e.Command == "NotificationWait" && status == 200 && t.MAPIWaitDisconnected && result == "mapi_status_10":
		// Only an in-flight wait on the exact session closed by Disconnect
		// qualifies. A new wait using a stale cookie is still a failure.
		e.WaitDisconnected = true
	case strings.HasPrefix(result, "calendar_"):
		e.Code = "calendar_write_failed"
	default:
		e.Code = strings.Clone(boundedLog(result))
	}
	if e.Code == "" && status >= 400 {
		e.Code = "HTTP " + strconv.Itoa(status)
	}
	if protocol == "ews" && e.Command == "GetAppManifests" && t.AppManifestRequested != nil {
		e.AppManifestRequested = t.AppManifestRequested
		if e.Code == "" && status == 200 {
			// A pointer preserves an explicit zero without retaining the trace.
			count := t.AppManifestCount
			e.AppManifestCount = &count
		}
	}
	return e, syncOp && e.Code == "" && status >= 200 && status < 300
}

// Inspect only numeric status fields emitted by the server in responses with
// known success values. Ping 2 indicates changes, MoveItems 3 indicates success.
func easDiagnosticStatus(cmd, xmlOut string) string {
	cmd = strings.ToLower(cmd)
	switch cmd {
	case "sync", "foldersync", "foldercreate", "folderdelete", "folderupdate", "meetingresponse", "ping", "moveitems", "itemoperations", "sendmail", "smartreply", "smartforward":
	default:
		return ""
	}
	for {
		_, tail, found := strings.Cut(xmlOut, "<Status>")
		if !found {
			return ""
		}
		value, rest, found := strings.Cut(tail, "</Status>")
		if !found {
			return ""
		}
		xmlOut = rest
		n, err := strconv.ParseUint(value, 10, 16)
		if err != nil {
			continue
		}
		success := n == 1
		switch cmd {
		case "moveitems":
			success = n == 3
		case "ping":
			success = n == 1 || n == 2
		}
		if !success {
			return "EAS " + strconv.Itoa(int(n))
		}
	}
}
