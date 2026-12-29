// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/tayga/tms/internal/storage"
)

const (
	ropSyncImportHierarchy = 0x73
	mapiNoParentFolder     = 0x80040803
	mapiFolderHasChildren  = 0x80040609
	mapiFolderHasMessages  = 0x8004060a
	mapiFolderCycle        = 0x8004060b
)

type mapiHierarchyStore interface {
	CreateMAPIReplicaMailbox(context.Context, *storage.Mailbox, string, string, uint64, map[uint32][]byte) error
	RenameMAPIMailboxTree(context.Context, storage.MAPIMailboxRename, func() error, func() error) error
	UpdateMAPIHierarchyProperties(context.Context, string, uint64, string, string, map[uint32][]byte) error
	DeleteMAPIEmptyMailboxes(context.Context, string, []storage.MAPIEmptyMailbox) error
}

type mapiHierarchyChange struct {
	fid, parent uint64
	name        string
	source      []byte
	change      []byte
	client      mapiPCL
	class       string
	properties  map[uint32][]byte
}

type mapiHierarchyImportTrace struct {
	HierarchyCount int      `json:"hierarchy_count"`
	PropertyCount  int      `json:"property_count"`
	HierarchyTags  []string `json:"hierarchy_tags,omitempty"`
	PropertyTags   []string `json:"property_tags,omitempty"`
	Stage          string   `json:"stage"`
	KnownFolder    bool     `json:"known_folder,omitempty"`
	KnownParent    bool     `json:"known_parent,omitempty"`
}

func (b *mapiROPBatch) syncImportHierarchy(ctx context.Context, r *mapiReader, index int, collector uint32, object mapiObject) []byte {
	count := int(r.number(2))
	// Log only property tags, counts, and the stage at which decoding stopped.
	trace := mapiHierarchyImportTrace{HierarchyCount: count, Stage: "hierarchy"}
	request := traceRequestFromContext(ctx)
	traceIndex := -1
	if request != nil && len(request.MAPIHierarchyImports) < 8 {
		traceIndex = len(request.MAPIHierarchyImports)
		defer func() { request.MAPIHierarchyImports = append(request.MAPIHierarchyImports, trace) }()
	}
	if count != 6 {
		r.bad = true
		return nil
	}
	tags := []uint32{fxParentSource, fxSourceKey, fxModified, fxChangeKey, fxPredecessor, 0x3001001f}
	var values [6]mapiDraftValue
	for i, tag := range tags {
		received := uint32(r.number(4))
		trace.HierarchyTags = append(trace.HierarchyTags, fmt.Sprintf("0x%08x", received))
		if received != tag && !(tag == 0x3001001f && received == 0x3001001e) {
			r.bad = true
			return nil
		}
		values[i] = mapiReadDraftValue(r, uint16(received), 1252)
	}
	propCount := int(r.number(2))
	trace.PropertyCount = propCount
	trace.Stage = "properties"
	if propCount > mapiMaxColumns || propCount > len(r.data)/4 {
		r.bad = true
		return nil
	}
	properties := make(map[uint32][]byte)
	class := ""
	var propertyStatus uint32
	for range propCount {
		tag := uint32(r.number(4))
		if len(trace.PropertyTags) < 16 {
			trace.PropertyTags = append(trace.PropertyTags, fmt.Sprintf("0x%08x", tag))
		}
		input := r.data
		mapiReadFolderProperty(r, uint16(tag))
		if r.bad {
			return nil
		}
		wire := input[:len(input)-len(r.data)]
		if len(wire) > mapiMaxFolderPropertySize {
			propertyStatus = mapiOutOfMemory
			continue
		}
		switch tag {
		case 0x3613001f, 0x3613001e:
			field := mapiReader{data: wire}
			class = mapiDraftString(&field, uint16(tag) == 0x001f, 1252)
		case 0x3004001e:
			field := mapiReader{data: wire}
			properties[0x3004001f] = mapiUnicode(nil, mapiDraftString(&field, false, 1252))
		case 0x3004001f, 0x10f4000b, 0x3fe4000b, 0x3fe5000b, 0x36da0102, mapiOSTID,
			0x36d81102, mapiAdditionalRenEntryIDsEx, mapiNetFolderFlags, 0x36e41102:
			properties[tag] = bytes.Clone(wire)
		case 0x30070040, // Creation time belongs to the server.
			mapiAppointmentEntryID, mapiContactEntryID, mapiJournalEntryID, mapiNoteEntryID, mapiTaskEntryID, mapiDraftsEntryID:
			// Publish the server's canonical EntryIDs, including for Outlook's bootstrap uploads.
		default:
			propertyStatus = mapiNotSupported
		}
	}
	trace.Stage = "collector"
	reply := func(code uint32) []byte { return mapiROPResult(ropSyncImportHierarchy, index, code) }
	if object.kind != mapiSyncObject || !object.sync.collector || object.sync.kind != mapiSyncHierarchy ||
		object.sync.upload.tag != 0 {
		return reply(mapiInvalidObject)
	}
	if propertyStatus != 0 {
		trace.Stage = "unsupported_properties"
		return reply(propertyStatus)
	}
	trace.Stage = "keys"
	replica := b.syncReplica()
	key, parent, change := values[1].raw, values[0].raw, values[3].raw
	client, ok := mapiReadPCL(values[4].raw)
	if !ok || !client.include(change) {
		trace.Stage = "change_key"
		return reply(mapiBadROP)
	}
	if bytes.Equal(change[:16], replica) {
		trace.Stage = "server_change_key"
		return reply(mapiBadROP)
	}
	if len(key) != 22 || !bytes.Equal(key[:16], replica) || !validMAPIFolderLeaf(values[5].text) {
		trace.Stage = "source_key_or_name"
		return reply(mapiBadROP)
	}
	parentFID := object.folder
	if len(parent) != 0 {
		if len(parent) != 22 || !bytes.Equal(parent[:16], replica) {
			trace.Stage = "parent_key"
			return reply(mapiNoParentFolder)
		}
		parentFID = mapiReplicaID(mapiWireCounter(parent[16:]))
	}
	update := mapiHierarchyChange{fid: mapiReplicaID(mapiWireCounter(key[16:])), parent: parentFID,
		name: values[5].text, source: bytes.Clone(key), change: bytes.Clone(change), client: client,
		class: class, properties: properties}
	trace.KnownFolder = b.tree.folders[update.fid].fid != 0
	trace.KnownParent = b.tree.folders[update.parent].fid != 0
	b.effects = append(b.effects, mapiWriteEffect{apply: func(ctx context.Context) uint32 {
		lock := b.syncLock()
		lock.Lock()
		defer lock.Unlock()
		// Commit follows decoding of all ROPs. Keep only a reason and a
		// property tag for conflicts, never folder names or field values.
		code := b.commitSyncHierarchy(ctx, object.folder, collector, update, &trace)
		if traceIndex >= 0 {
			request.MAPIHierarchyImports[traceIndex].Stage = trace.Stage
		}
		return code
	}})
	trace.Stage = "accepted"
	return append(reply(0), make([]byte, 8)...)
}

func validMAPIFolderLeaf(name string) bool {
	return name != "" && len(name) <= 150 && strings.TrimSpace(name) == name && !strings.HasPrefix(name, ".") &&
		!strings.ContainsAny(name, "/\\") && strings.IndexFunc(name, unicode.IsControl) < 0 &&
		!strings.EqualFold(name, "cur") && !strings.EqualFold(name, "new") && !strings.EqualFold(name, "tmp")
}

func mapiTreeContains(tree *mapiFolderTree, anchor, fid uint64) bool {
	for depth := 0; fid != 0 && depth <= len(tree.folders); depth++ {
		if fid == anchor {
			return true
		}
		fid = tree.folders[fid].parent
	}
	return false
}

func (b *mapiROPBatch) commitSyncHierarchy(ctx context.Context, anchor uint64, collector uint32, change mapiHierarchyChange, trace *mapiHierarchyImportTrace) uint32 {
	store, ok := b.store.(mapiHierarchyStore)
	versions, hasVersions := b.store.(mapiLineageStore)
	if !ok || !hasVersions || b.mail == nil {
		return mapiNotSupported
	}
	tree, err := loadMAPIFolders(ctx, b.store, b.user)
	if err != nil {
		return mapiCallFailed
	}
	parent := tree.folders[change.parent]
	if parent.fid == 0 || !mapiTreeContains(tree, anchor, parent.fid) {
		return mapiNoParentFolder
	}
	var parentName string
	if parent.fid == tree.special[0] {
		parent.fid = tree.special[3]
	} else if parent.fid != tree.special[3] {
		if parent.shared || parent.kind != kindMail || parent.mailbox == "" {
			return mapiAccessDenied
		}
		parentName, err = b.mapiMailboxName(ctx, parent.mailbox)
		if err != nil {
			return mapiNoParentFolder
		}
	}
	name := change.name
	if parentName != "" {
		name = parentName + "/" + name
	}
	if len(name) > 1024 {
		return mapiAccessDenied
	}
	scope := mapiSyncScope(mapiSyncHierarchy, tree.special[0])
	real := tree.folders[change.fid]
	for _, tag := range []uint32{0x36d81102, mapiAdditionalRenEntryIDsEx, 0x36e41102} {
		if change.fid != tree.special[4] && change.fid != tree.special[0] {
			delete(change.properties, tag)
		}
	}
	if !change.setContainerClass(real) {
		return mapiNotSupported
	}
	if real.fid == 0 {
		if protectedEWSMailbox(name) || tree.childByName(parent.fid, change.name).fid != 0 {
			return mapiDuplicateName
		}
		return b.createSyncFolder(ctx, store, tree, collector, change, parent.fid, name, parentName, scope)
	}
	if !mapiTreeContains(tree, anchor, real.fid) || real.shared {
		return mapiAccessDenied
	}
	sameLocation := real.parent == parent.fid && (real.name == change.name ||
		protectedEWSMailbox(real.name) && strings.EqualFold(real.name, change.name))
	// A cached client may replay an identical snapshot with an old PCL,
	// including after changes to children. There is no write to arbitrate
	// when the parent, name and every accepted property already match.
	unchanged := func() bool {
		if !sameLocation {
			trace.Stage = "conflict_location"
			return false
		}
		// Only compare persisted values. The batch may have staged other
		// writes to this folder that have not yet been committed.
		props, ok := b.store.(mapiFolderPropertyStore)
		if !ok && len(change.properties) > 0 {
			trace.Stage = "conflict_no_store"
			return false
		}
		for tag, want := range change.properties {
			got, err := props.MAPIFolderProperty(ctx, b.user.ID, real.fid, tag)
			if err != nil || got == nil || !bytes.Equal(got, want) {
				trace.Stage = fmt.Sprintf("conflict_property_0x%08x", tag)
				return false
			}
		}
		trace.Stage = "unchanged"
		return true
	}
	existing, err := versions.MAPISyncObserved(ctx, b.user.ID, scope, mapiGlobalCounter(real.fid))
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			if unchanged() {
				return mapiSyncIgnore
			}
			return mapiSyncConflict
		}
		return mapiCallFailed
	}
	server, valid := mapiReadPCL(existing.Lineage)
	if !valid || !server.include(mapiXID(b.syncReplica(), existing.Counter)) {
		return mapiCallFailed
	}
	if server.contains(change.change) {
		return mapiSyncIgnore
	}
	hasChildren := mapiHasChildFolders(tree, real.fid)
	if existing.Revision != tree.hierarchyRevision(real, hasChildren) || !change.client.includesAll(server) {
		if unchanged() {
			return mapiSyncIgnore
		}
		return mapiSyncConflict
	}
	chain := change.client.marshal()
	if len(chain) > mapiMaxPCLBytes-25 {
		return mapiOutOfMemory
	}
	importCtx := storage.WithMAPISyncImport(ctx, b.user.ID, scope, existing, chain)
	if sameLocation {
		if err := store.UpdateMAPIHierarchyProperties(importCtx, b.user.ID, real.fid, existing.ID, existing.Revision, change.properties); err != nil {
			return mapiHierarchyError(err)
		}
		b.refreshSyncHierarchy(ctx, collector, scope, real.fid)
		return 0
	}
	if real.kind != kindMail || real.mailbox == "" || protectedEWSMailbox(name) {
		return mapiAccessDenied
	}
	if sibling := tree.childByName(parent.fid, change.name); sibling.fid != 0 && sibling.fid != real.fid {
		return mapiDuplicateName
	}
	oldName, err := b.mapiMailboxName(ctx, real.mailbox)
	if err != nil || protectedEWSMailbox(oldName) {
		return mapiAccessDenied
	}
	if mapiTreeContains(tree, real.fid, parent.fid) {
		return mapiFolderCycle
	}
	path, err := b.mail.EnsureUser(b.user.Email)
	if err != nil {
		return mapiCallFailed
	}
	var oldRelative, relative string
	oldRelative, err = filepath.Rel(b.mail.Root, filepath.Join(path, "."+oldName))
	if err == nil {
		relative, err = filepath.Rel(b.mail.Root, filepath.Join(path, "."+name))
	}
	if err != nil {
		return mapiCallFailed
	}
	if parentName != "" {
		if _, err := b.mail.EnsureFolder(b.user.Email, parentName); err != nil {
			return mapiCallFailed
		}
	}
	real.parent, real.name = parent.fid, change.name
	route := storage.MAPIMailboxRename{User: b.user.ID, ID: real.mailbox, OldName: oldName, Name: name, Parent: parentName,
		DiskPath: filepath.Join(path, "."+name), OldRelativePath: oldRelative, RelativePath: relative,
		SyncVersionID: existing.ID, Revision: tree.hierarchyRevision(real, hasChildren), Folder: real.fid, Properties: change.properties}
	if err := store.RenameMAPIMailboxTree(importCtx, route,
		func() error {
			if oldName == name {
				return nil
			}
			return b.mail.RenameFolder(b.user.Email, oldName, name)
		}, func() error {
			if oldName == name {
				return nil
			}
			return b.mail.RenameFolder(b.user.Email, name, oldName)
		}); err != nil {
		return mapiHierarchyError(err)
	}
	b.refreshSyncHierarchy(ctx, collector, scope, real.fid)
	return 0
}

func (change mapiHierarchyChange) setContainerClass(existing mapiFolder) bool {
	if change.class == "" || strings.EqualFold(change.class, mapiCollectionClass(existing.kind, true)) {
		return true
	}
	if existing.kind != kindMail {
		return false
	}
	for _, class := range []string{"IPF.Note.OutlookHomepage", "IPF.Journal", "IPF.Configuration"} {
		if strings.EqualFold(change.class, class) {
			change.properties[0x3613001f] = mapiUnicode(nil, class)
			return true
		}
	}
	return false
}

func (b *mapiROPBatch) createSyncFolder(ctx context.Context, store mapiHierarchyStore, tree *mapiFolderTree, collector uint32,
	change mapiHierarchyChange, parent uint64, name, parentName, scope string,
) uint32 {
	key, status := b.newReplicaKey(ctx, change.source)
	if status == mapiSyncObjectGone {
		replica := b.store.(mapiReplicaStore)
		old, err := replica.MAPIReplicaObject(ctx, b.user.ID, mapiGlobalCounter(change.fid))
		if err == nil && old.Kind == "folder" && old.Active {
			// A folder that has since been deleted remains a tombstone.
			for _, known := range tree.folders {
				if known.mailbox == old.ID {
					return mapiSyncIgnore
				}
			}
		}
	}
	if status != 0 {
		return status
	}
	id := b.nativeReplicaID("folder", key)
	if _, err := b.store.GetMailbox(ctx, b.user.ID, name); err == nil {
		return mapiSyncConflict
	} else if !errors.Is(err, storage.ErrNotFound) {
		return mapiCallFailed
	}
	path, err := b.mail.EnsureFolder(b.user.Email, name)
	if err != nil {
		return mapiCallFailed
	}
	chain := change.client.marshal()
	if len(chain) > mapiMaxPCLBytes-25 {
		return mapiOutOfMemory
	}
	receipt := storage.MAPIReplicaImport{User: b.user.ID, Kind: "folder", ID: id, Scope: scope,
		VersionID: fmt.Sprintf("%016x", change.fid), Key: key, Lineage: chain, Read: true}
	folder := mapiFolder{fid: change.fid, parent: parent, name: change.name, mailbox: id}
	box := &storage.Mailbox{ID: id, UserID: b.user.ID, Name: name, Path: path}
	if err := store.CreateMAPIReplicaMailbox(storage.WithMAPIReplicaImport(ctx, receipt), box,
		parentName, tree.hierarchyRevision(folder, false), folder.fid, change.properties); err != nil {
		return mapiHierarchyError(err)
	}
	b.refreshSyncHierarchy(ctx, collector, scope, change.fid)
	return 0
}

func (b *mapiROPBatch) mapiMailboxName(ctx context.Context, id string) (string, error) {
	box, err := b.store.GetMailboxByID(ctx, id)
	if err != nil {
		return "", err
	}
	if box.UserID != b.user.ID {
		return "", storage.ErrUnauthorized
	}
	return box.Name, nil
}

func mapiHasChildFolders(tree *mapiFolderTree, fid uint64) bool {
	for _, folder := range tree.folders {
		if folder.parent == fid {
			return true
		}
	}
	return false
}

func (tree *mapiFolderTree) hierarchyRevision(f mapiFolder, hasChildren bool) string {
	revision := fmt.Sprintf("%016x:%v:%d:%s:%s", f.parent, hasChildren, f.kind, f.collection, f.name)
	if f.fid == tree.special[4] {
		// Invalidate older Inbox revisions that lack the Tasks EntryID.
		revision += ":special-folder-entryids:tasks-v1"
	}
	return revision
}

func mapiHierarchyError(err error) uint32 {
	switch {
	case errors.Is(err, storage.ErrNotFound):
		return mapiNoParentFolder
	case errors.Is(err, storage.ErrUnauthorized):
		return mapiAccessDenied
	case errors.Is(err, storage.ErrMessageChanged), errors.Is(err, storage.ErrAlreadyExists):
		return mapiSyncConflict
	case errors.Is(err, storage.ErrMAPIFolderChildren):
		return mapiFolderHasChildren
	case errors.Is(err, storage.ErrMAPIFolderMessages):
		return mapiFolderHasMessages
	default:
		return mapiCallFailed
	}
}

func (b *mapiROPBatch) refreshSyncHierarchy(ctx context.Context, collector uint32, scope string, fid uint64) {
	if tree, err := loadMAPIFolders(ctx, b.store, b.user); err == nil {
		b.tree, b.visible = tree, nil
	}
	b.acknowledgeSyncChange(ctx, collector, scope, mapiGlobalCounter(fid))
}

func (b *mapiROPBatch) deleteSyncHierarchy(ctx context.Context, anchor uint64, keys []uint64, seen mapiIDSet) uint32 {
	store, ok := b.store.(mapiHierarchyStore)
	versions, hasVersions := b.store.(mapiLineageStore)
	if !ok || !hasVersions {
		return mapiNotSupported
	}
	lock := b.syncLock()
	lock.Lock()
	defer lock.Unlock()
	tree, err := loadMAPIFolders(ctx, b.store, b.user)
	if err != nil {
		return mapiCallFailed
	}
	scope := mapiSyncScope(mapiSyncHierarchy, tree.special[0])
	var removals []storage.MAPIEmptyMailbox
	for _, key := range keys {
		folder := tree.folders[mapiReplicaID(key)]
		if folder.fid == 0 {
			continue
		}
		if folder.fid == anchor || !mapiTreeContains(tree, anchor, folder.fid) || folder.shared ||
			folder.kind != kindMail || folder.mailbox == "" {
			return mapiAccessDenied
		}
		name, err := b.mapiMailboxName(ctx, folder.mailbox)
		if err != nil || protectedEWSMailbox(name) {
			return mapiAccessDenied
		}
		version, err := versions.MAPISyncObserved(ctx, b.user.ID, scope, key)
		if err != nil || !seen.has(version.Counter) ||
			version.Revision != tree.hierarchyRevision(folder, mapiHasChildFolders(tree, folder.fid)) {
			return mapiSyncConflict
		}
		removals = append(removals, storage.MAPIEmptyMailbox{ID: folder.mailbox, Name: name})
	}
	if len(removals) == 0 {
		return 0
	}
	if err := store.DeleteMAPIEmptyMailboxes(ctx, b.user.ID, removals); err != nil {
		return mapiHierarchyError(err)
	}
	if tree, err := loadMAPIFolders(ctx, b.store, b.user); err == nil {
		b.tree, b.visible = tree, nil
	}
	return 0
}
