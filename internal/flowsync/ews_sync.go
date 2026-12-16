// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/tayga/tms/internal/storage"
)

func (h *ewsHandler) syncEWSItems(ctx context.Context, u *storage.User, body string) (string, error) {
	folder, err := h.resolveEWSFolder(ctx, u, body)
	if err != nil {
		return ewsOperationError("SyncFolderItems", "ErrorFolderNotFound", "folder unavailable"), nil
	}
	if trace := traceRequestFromContext(ctx); trace != nil && trace.diagnostics != nil {
		trace.collectionID = folder
	}
	// Resolve and check ownership before loading any state or listing items.
	if err := h.readableEWSCollection(ctx, u, folder); err != nil && systemFolderName(u, folder) == "" {
		return ewsOperationError("SyncFolderItems", "ErrorAccessDenied", "folder unavailable"), nil
	}
	shape, err := parseEWSMailShape(body)
	if err != nil {
		return "", err
	}
	token := extractTag(body, "SyncState")
	client, key := "ews:"+storage.NewID(), ""
	if token != "" {
		parts := strings.SplitN(token, "/", 2)
		if len(parts) != 2 || !strings.HasPrefix(parts[0], "ews:") || strings.HasPrefix(parts[0], firstMailPrefix) || parts[1] == "" {
			return ewsOperationError("SyncFolderItems", "ErrorInvalidSyncStateData", "invalid sync state"), nil
		}
		client, key = parts[0], parts[1]
	}
	unlock, err := h.lockEWSSync(ctx, ewsSyncLockKey{u.ID, client, folder})
	if err != nil {
		return "", err
	}
	defer unlock()
	state, err := loadCollectionState(ctx, h.store, u.ID, client, folder)
	if err != nil {
		return "", err
	}
	access, err := h.ewsAccessSignature(ctx, u)
	if err != nil {
		return "", err
	}
	// Do not replay a cached GAL response after a contact or its chat
	// permissions changed, even for an otherwise identical sync request.
	if folder == galFolderID(u) {
		ctx = h.withGALSnapshot(ctx, u)
		contacts, err := h.galContacts(ctx, u)
		if err != nil {
			return "", err
		}
		access += "\x00gal:" + galChangeKey(contacts)
	}
	fingerprint := digest(body)
	if access != "" {
		fingerprint = digest(body + "\x00" + access)
	}
	if key != "" && key == state.PreviousKey && fingerprint == state.RequestHash && h.replayCalendarPrivacy(ctx, u, state.Response) {
		return shape.projectCachedMailSync(repairEWSTimeZoneNames(state.Response))
	}
	// Only the owner of a mail folder can resume an older page. Calendar,
	// delegated and other collections keep their strict access/replay rules.
	// Recovery is scoped to the owner's mail collections, never delegates.
	mb, err := h.store.GetMailboxByID(ctx, folder)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return "", err
	}
	ownedMail := mb != nil && mb.UserID == u.ID
	if ownedMail && state.Key == "" && strings.HasPrefix(key, "p1.") {
		state, err = h.firstMailSnapshot(ctx, u.ID, client, folder, key)
		if err != nil {
			return "", err
		}
	}
	previous, refresh := state.Items, state.MailRefresh
	resuming := token != "" && (state.Key == "" || state.Key != key)
	if resuming {
		var ok bool
		if ownedMail {
			previous, refresh, ok = state.mailSnapshot(key)
		}
		if !ok {
			return ewsOperationError("SyncFolderItems", "ErrorInvalidSyncStateData", "invalid sync state"), nil
		}
	}
	full, err := h.findItem(ctx, u, body)
	if err != nil {
		return "", err
	}
	doc, err := parseProtocolXML([]byte(full))
	if err != nil {
		return "", err
	}
	nodes := map[string]*protocolNode{}
	hashes := map[string]string{}
	if doc.find("Items") == nil && ownedMail {
		// A failed listing must never be treated as an empty mailbox.
		return ewsOperationError("SyncFolderItems", "ErrorInternalServerError", "mail listing unavailable"), nil
	}
	if items := doc.find("Items"); items != nil {
		for _, item := range items.Children {
			id := nodeAttr(item.find("ItemId"), "Id")
			nodes[id] = item
			if folder == galFolderID(u) && item.Name.Local == "Contact" {
				// Text and HTML representations of the same directory card
				// share one version. A different shape is not a new edit.
				hashes[id] = nodeAttr(item.child("ItemId"), "ChangeKey")
			} else {
				hashes[id] = digest(item.render())
			}
		}
	}
	limit := 100
	if n, e := strconv.Atoi(extractTag(body, "MaxChangesReturned")); e == nil && n > 0 {
		limit = n
	}
	if limit > 512 {
		limit = 512
	}
	// New clients already see Create for the whole folder. Only clients
	// with a valid prior cursor need a pass of Update for known items.
	var boundary *string
	if ownedMail && mb.EWSRecoveryNS > 0 {
		generation := mb.EWSRecoveryNS
		switch {
		case token == "":
			refresh = &ewsMailRefresh{Generation: generation}
		case refresh == nil || refresh.Generation != generation:
			boundary = new(string)
		case refresh.After != "":
			boundary = &refresh.After
		}
	}
	ids, nextItems, more := diffItemPage(previous, hashes, limit, boundary)
	if boundary != nil {
		refresh = &ewsMailRefresh{Generation: mb.EWSRecoveryNS}
		if more {
			refresh.After = max(*boundary, ids[len(ids)-1])
		}
	}
	// Idle polling must not consume the replay window or invalidate the
	// last cursor the mail client actually wrote to disk.
	unchanged := ownedMail && key != "" && !resuming && boundary == nil && len(ids) == 0
	next := key
	firstPage := ownedMail && token == "" && more && shape.idOnly && !shape.mime && len(shape.fields) == 0 && len(shape.extended) == 0
	if firstPage {
		next, err = h.firstMailKey(ctx, u.ID, client, folder, nextItems, refresh)
		if err != nil {
			return "", err
		}
	} else if !unchanged {
		next = storage.NewID()
	}
	var out strings.Builder
	fmt.Fprintf(&out, `<m:SyncFolderItemsResponse xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages" xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types"><m:ResponseMessages><m:SyncFolderItemsResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:SyncState>%s/%s</m:SyncState><m:IncludesLastItemInRange>%t</m:IncludesLastItemInRange><m:Changes>`, client, next, !more)
	for _, id := range ids {
		item, exists := nodes[id]
		if !exists {
			fmt.Fprintf(&out, `<t:Delete><t:ItemId Id="%s"/></t:Delete>`, xmlEscape(id))
			continue
		}
		op := "Create"
		if _, seen := previous[id]; seen {
			op = "Update"
		}
		if item.Name.Local == "Message" {
			if props := shape.subjectProperties(item.value("Subject")); props != "" {
				// Add requested computed properties after hashing the item, so
				// a client requesting a different shape cannot reset its cursor.
				if extensions, parseErr := parseProtocolXML([]byte(`<Properties xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types">` + props + `</Properties>`)); parseErr == nil {
					item.Children = append(item.Children, extensions.Children[0].Children...)
				}
			}
			shape.projectMessage(item)
		}
		fmt.Fprintf(&out, `<t:%s>%s</t:%s>`, op, item.render(), op)
	}
	out.WriteString(`</m:Changes></m:SyncFolderItemsResponseMessage></m:ResponseMessages></m:SyncFolderItemsResponse>`)
	result := out.String()
	if unchanged || firstPage {
		return result, nil
	}
	saved := collectionState{Key: next, Items: nextItems, PreviousKey: key, RequestHash: fingerprint, Response: result}
	if ownedMail {
		saved.MailHistory = state.mailHistoryAfter(nextItems)
		saved.MailRefresh = refresh
	}
	err = saveCollectionState(ctx, h.store, u.ID, client, folder, saved)
	if trace := traceRequestFromContext(ctx); err == nil && trace != nil {
		trace.EWSCursorRecovered = resuming
		if boundary != nil {
			trace.EWSFolderRefresh = "last"
			if more {
				trace.EWSFolderRefresh = "page"
			}
		}
	}
	return result, err
}

func (h *ewsHandler) syncEWSHierarchy(ctx context.Context, u *storage.User, body string) (string, error) {
	folder := "hierarchy"
	includeSystem := false
	recoveryParent := ""
	request, err := parseProtocolXML([]byte(body))
	if err != nil {
		return "", err
	}
	if ref := request.find("SyncFolderId"); ref != nil {
		id, err := h.resolveEWSFolder(ctx, u, ref.render())
		if err != nil {
			return ewsOperationError("SyncFolderHierarchy", "ErrorFolderNotFound", "Folder unavailable"), nil
		}
		if trace := traceRequestFromContext(ctx); trace != nil && trace.diagnostics != nil {
			trace.collectionID = id
		}
		includeSystem = id == ewsStoreRootID(u)
		if !includeSystem && h.isOwnedEWSRecoveryFolder(ctx, u, id) {
			includeSystem = true
			recoveryParent = id
			folder += ":" + id
		}
	}
	token := extractTag(body, "SyncState")
	client, key := "ews:"+storage.NewID(), ""
	if token != "" {
		parts := strings.SplitN(token, "/", 2)
		if len(parts) != 2 || !strings.HasPrefix(parts[0], "ews:") {
			return ewsOperationError("SyncFolderHierarchy", "ErrorInvalidSyncStateData", "invalid sync state"), nil
		}
		client, key = parts[0], parts[1]
	}
	unlock, err := h.lockEWSSync(ctx, ewsSyncLockKey{u.ID, client, folder})
	if err != nil {
		return "", err
	}
	defer unlock()
	state, err := loadCollectionState(ctx, h.store, u.ID, client, folder)
	if err != nil {
		return "", err
	}
	access, err := h.ewsAccessSignature(ctx, u)
	if err != nil {
		return "", err
	}
	// A previously returned hierarchy page may include a now hidden GAL.
	enabled, err := h.galEnabled(ctx, u)
	if err != nil {
		return "", err
	}
	if enabled {
		access += "\x00gal:" + galFolderID(u)
	}
	fingerprint := digest(body)
	if access != "" {
		fingerprint = digest(body + "\x00" + access)
	}
	if key != "" && key == state.PreviousKey && fingerprint == state.RequestHash {
		return state.Response, nil
	}
	if token != "" && (state.Key == "" || state.Key != key) {
		return ewsOperationError("SyncFolderHierarchy", "ErrorInvalidSyncStateData", "invalid sync state"), nil
	}
	full, err := h.findFolderTree(ctx, u, includeSystem)
	if err != nil {
		return "", err
	}
	doc, err := parseProtocolXML([]byte(full))
	if err != nil {
		return "", err
	}
	nodes := map[string]*protocolNode{}
	hashes := map[string]string{}
	if items := doc.find("Folders"); items != nil {
		parents := make(map[string]string, len(items.Children))
		if recoveryParent != "" {
			for _, item := range items.Children {
				parents[nodeAttr(item.child("FolderId"), "Id")] = nodeAttr(item.child("ParentFolderId"), "Id")
			}
		}
		for _, item := range items.Children {
			id := nodeAttr(item.child("FolderId"), "Id")
			if recoveryParent != "" && !ewsFolderDescendant(parents, id, recoveryParent, true) {
				continue
			}
			nodes[id] = item
			hashes[id] = ewsHierarchyHash(item)
			// Upgrade an unchanged legacy full-XML snapshot without emitting a
			// synthetic folder update. Changed legacy snapshots converge once.
			if state.Items[id] == digest(item.render()) {
				state.Items[id] = hashes[id]
			}
		}
	}
	limit := 100
	if n, e := strconv.Atoi(extractTag(body, "MaxChangesReturned")); e == nil && n > 0 {
		limit = n
	}
	if limit > 512 {
		limit = 512
	}
	ids, nextItems, more := diffEWSFolders(state.Items, hashes, nodes, limit)
	next := storage.NewID()
	var out strings.Builder
	fmt.Fprintf(&out, `<m:SyncFolderHierarchyResponse xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages" xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types"><m:ResponseMessages><m:SyncFolderHierarchyResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:SyncState>%s/%s</m:SyncState><m:IncludesLastFolderInRange>%t</m:IncludesLastFolderInRange><m:Changes>`, client, next, !more)
	for _, id := range ids {
		item, exists := nodes[id]
		if !exists {
			fmt.Fprintf(&out, `<t:Delete><t:FolderId Id="%s"/></t:Delete>`, xmlEscape(id))
			continue
		}
		op := "Create"
		if _, seen := state.Items[id]; seen {
			op = "Update"
		}
		fmt.Fprintf(&out, `<t:%s>%s</t:%s>`, op, item.render(), op)
	}
	out.WriteString(`</m:Changes></m:SyncFolderHierarchyResponseMessage></m:ResponseMessages></m:SyncFolderHierarchyResponse>`)
	result := out.String()
	err = saveCollectionState(ctx, h.store, u.ID, client, folder, collectionState{Key: next, Items: nextItems, PreviousKey: key, RequestHash: fingerprint, Response: result})
	return result, err
}

// EWS excludes message/unread count changes from SyncFolderHierarchy. They
// belong to item synchronization; treating them as folder renames can prevent
// native clients from advancing their hierarchy cursor.
func ewsHierarchyHash(folder *protocolNode) string {
	ref := folder.child("FolderId")
	id := nodeAttr(ref, "Id")
	fields := []string{
		folder.Name.Local, id,
		nodeAttr(folder.child("ParentFolderId"), "Id"),
		folder.value("DisplayName"), folder.value("FolderClass"),
	}
	if alias := folder.value("DistinguishedFolderId"); alias != "" {
		fields = append(fields, alias)
	}
	// A subscription created after restart has no event for earlier directory
	// changes. The virtual GAL's per-viewer key lets cached clients discover
	// those contact updates on their next hierarchy sync.
	if folder.Name.Local == "ContactsFolder" {
		if folder.value("DistinguishedFolderId") == "contacts" {
			fields = append(fields, folder.value("ChildFolderCount"))
		}
		if strings.HasPrefix(id, "ews-gal:") {
			fields = append(fields, nodeAttr(ref, "ChangeKey"))
		} else if rights := folder.child("EffectiveRights"); rights != nil {
			// Advertise newly supplied permissions once to existing clients.
			// A contact edit must not invalidate the entire folder hierarchy.
			fields = append(fields, rights.render())
		}
	}
	return "hierarchy-v2:" + digest(strings.Join(fields, "\x00"))
}

// A client creates folders in response order. Order the complete change set
// before paging so a new parent always arrives before any of its descendants.
func diffEWSFolders(previous, current map[string]string, nodes map[string]*protocolNode, limit int) ([]string, map[string]string, bool) {
	ids, _, _ := diffItems(previous, current, len(previous)+len(current))
	sort.Strings(ids)
	changed := make(map[string]bool, len(ids))
	for _, id := range ids {
		changed[id] = true
	}
	ordered := make([]string, 0, len(ids))
	visited := map[string]bool{}
	var visit func(string)
	visit = func(id string) {
		if visited[id] {
			return
		}
		visited[id] = true
		if node := nodes[id]; node != nil {
			parent := extractAttr(node.render(), "ParentFolderId", "Id")
			if changed[parent] {
				visit(parent)
			}
		}
		ordered = append(ordered, id)
	}
	for _, id := range ids {
		visit(id)
	}
	more := len(ordered) > limit
	if more {
		ordered = ordered[:limit]
	}
	next := make(map[string]string, len(previous)+len(ordered))
	for id, hash := range previous {
		next[id] = hash
	}
	for _, id := range ordered {
		if hash, ok := current[id]; ok {
			next[id] = hash
		} else {
			delete(next, id)
		}
	}
	return ordered, next, more
}
