// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tayga/tms/internal/storage"
)

func (c *mapiCall) folderOperation() []byte {
	r := c.r
	var flags, src uint64
	var dest int
	var recursive bool
	var name string
	switch c.op {
	case ropGetSearchCriteria, ropSetSearchCriteria:
		var f mapiFolder
		if c.object.kind == mapiFolderObject {
			f = c.tree.folders[c.object.folder]
		}
		return c.searchCriteria(f)
	case ropDeleteFolder:
		flags = r.number(1)
		src = r.number(8)
		if flags&^0x15 != 0 {
			return c.completion(mapiInvalidParameter)
		}
	default:
		dest = int(r.number(1))
		r.number(1)
		if c.op == ropCopyFolder {
			recursive = r.number(1) != 0
		}
		wide := r.number(1) != 0
		src = r.number(8)
		name = mapiDraftString(r, wide, 1252)
	}
	fail := c.completion
	if r.bad {
		return fail(mapiInvalidObject)
	}
	if c.object.kind != mapiFolderObject {
		return fail(mapiNotSupported)
	}
	f := c.tree.folders[src]
	if f.fid == 0 || f.parent != c.object.folder {
		return fail(mapiNotFound)
	}
	if f.shared || c.mail == nil {
		return fail(mapiAccessDenied)
	}
	if c.op == ropDeleteFolder {
		return c.emptyTree(f, true, flags&16 != 0, flags)
	}
	_, o := c.target(dest)
	if o.kind == 0 {
		return c.badDestination(dest, true)
	}
	if o.kind != mapiFolderObject {
		return fail(mapiNotSupported)
	}
	to := c.tree.folders[o.folder]
	if to.folderType == mapiSearchFolder {
		return fail(0x460)
	}
	if to.shared || to.kind != kindMail || to.fid != c.tree.special[3] && to.mailbox == "" || f.mailbox == "" {
		return fail(mapiAccessDenied)
	}
	if mapiTreeContains(c.tree, src, to.fid) {
		return fail(mapiFolderCycle)
	}
	if name == "" {
		name = f.name
	}
	if !validMAPIFolderLeaf(name) {
		return fail(mapiInvalidParameter)
	}
	leaf := name
	if c.tree.childByName(to.fid, name).fid != 0 {
		return fail(mapiDuplicateName)
	}
	parent := ""
	if to.mailbox != "" {
		var err error
		parent, err = c.mapiMailboxName(c.ctx, to.mailbox)
		if err != nil {
			return fail(mapiAccessDenied)
		}
		name = parent + "/" + name
	}
	if !safeMailPath(name) || protectedEWSMailbox(name) {
		return fail(mapiAccessDenied)
	}
	old, err := c.mapiMailboxName(c.ctx, f.mailbox)
	if err != nil {
		return fail(mapiAccessDenied)
	}
	if !safeMailPath(old) || c.op == ropMoveFolder && protectedEWSMailbox(old) {
		return fail(mapiAccessDenied)
	}
	items := []mapiFolder{f}
	if recursive {
		items = append(items, c.tree.children(src, true)...)
	}
	response := c.completion(0)
	c.effects = append(c.effects, mapiWriteEffect{answer: response, apply: func(ctx context.Context) uint32 {
		lock := c.syncLock()
		lock.Lock()
		defer lock.Unlock()
		defer c.reloadFolders(ctx)
		// Revalidate both ends after earlier ROPs. Storage CreateMailbox is
		// idempotent and would silently merge with an existing destination.
		latest, err := loadMAPIFolders(ctx, c.store, c.user)
		if err != nil {
			return mapiCallFailed
		}
		if !sameMailFolder(latest.folders[src], f) || !sameMailFolder(latest.folders[to.fid], to) {
			return mapiNotFound
		}
		if mapiTreeContains(latest, src, to.fid) {
			return mapiFolderCycle
		}
		if latest.childByName(to.fid, leaf).fid != 0 {
			return mapiDuplicateName
		}
		if to.mailbox != "" {
			if current, err := c.mapiMailboxName(ctx, to.mailbox); err != nil || current != parent {
				return mapiNotFound
			}
		}
		if c.op == ropMoveFolder {
			return c.renameFolder(ctx, f, old, name, parent)
		}
		db, ok := c.store.(mapiOnlineFolderStore)
		if !ok {
			return mapiNotSupported
		}
		type copyEntry struct {
			from   mapiFolder
			target string
		}
		var plan []copyEntry
		for _, item := range items {
			if item.shared || item.mailbox == "" || !sameMailFolder(latest.folders[item.fid], item) {
				return mapiAccessDenied
			}
			from, err := c.mapiMailboxName(ctx, item.mailbox)
			if err != nil || from != old && !strings.HasPrefix(from, old+"/") {
				return mapiAccessDenied
			}
			target := name + strings.TrimPrefix(from, old)
			if !safeMailPath(target) {
				return mapiInvalidParameter
			}
			plan = append(plan, copyEntry{item, target})
		}
		// The hierarchy table sorts by display name, not by depth.
		slices.SortFunc(plan, func(a, b copyEntry) int { return len(a.target) - len(b.target) })
		for _, e := range plan {
			list, status := c.selectMail(ctx, e.from, nil, true)
			if status != 0 {
				return status
			}
			dir, err := c.mail.EnsureFolder(c.user.Email, e.target)
			if err != nil {
				return mapiCallFailed
			}
			box := &storage.Mailbox{ID: storage.NewID(), UserID: c.user.ID, Name: e.target, Path: dir}
			parentName := ""
			if n := strings.LastIndexByte(e.target, '/'); n >= 0 {
				parentName = e.target[:n]
			}
			if err := db.CreateMAPIOnlineFolder(ctx, c.user.ID, storage.MAPIPrivateFolder{}, box, parentName, nil); err != nil {
				if errors.Is(err, storage.ErrAlreadyExists) {
					return mapiDuplicateName
				}
				return mapiHierarchyError(err)
			}
			response[6] = 1
			dest := mapiFolder{fid: mapiObjectID(c.user, "folder", box.ID), mailbox: box.ID}
			if code := c.transferMail(ctx, e.from, list, dest, true, response); code != 0 {
				return code
			}
		}
		response[6] = 0
		return 0
	}})
	return response
}

func sameMailFolder(a, b mapiFolder) bool {
	return a.fid != 0 && a.fid == b.fid && a.parent == b.parent && a.name == b.name && a.mailbox == b.mailbox && !a.shared
}

func safeMailPath(path string) bool {
	if len(path) > 1024 {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if !validMAPIFolderLeaf(part) {
			return false
		}
	}
	return true
}

func (c *mapiCall) reloadFolders(ctx context.Context) {
	if tree, err := loadMAPIFolders(ctx, c.store, c.user); err == nil {
		c.tree, c.visible = tree, nil
	}
}

func (c *mapiCall) renameFolder(ctx context.Context, f mapiFolder, old, name, parent string) uint32 {
	if !safeMailPath(old) || !safeMailPath(name) || protectedEWSMailbox(old) || protectedEWSMailbox(name) {
		return mapiAccessDenied
	}
	db, ok := c.store.(mapiHierarchyStore)
	if !ok {
		return mapiNotSupported
	}
	home, err := c.mail.EnsureUser(c.user.Email)
	if err != nil {
		return mapiCallFailed
	}
	oldRel, err := filepath.Rel(c.mail.Root, filepath.Join(home, "."+old))
	if err != nil {
		return mapiCallFailed
	}
	dst := filepath.Join(home, "."+name)
	rel, err := filepath.Rel(c.mail.Root, dst)
	if err != nil {
		return mapiCallFailed
	}
	route := storage.MAPIMailboxRename{User: c.user.ID, ID: f.mailbox, OldName: old, Name: name, Parent: parent, DiskPath: dst, OldRelativePath: oldRel, RelativePath: rel, Folder: f.fid}
	if err := db.RenameMAPIMailboxTree(ctx, route, func() error { return c.mail.RenameFolder(c.user.Email, old, name) }, func() error { return c.mail.RenameFolder(c.user.Email, name, old) }); err != nil {
		return mapiHierarchyError(err)
	}
	return 0
}

type folderRemoval interface {
	mapiHierarchyStore
	associatedStore
	DeleteMAPIAssociated(context.Context, string, string, map[uint64]uint64) error
	DeleteMAPISearchFolder(context.Context, string, uint64, uint64) error
}

func (c *mapiCall) emptyTree(f mapiFolder, associated, hard bool, flags uint64) []byte {
	db, ok := c.store.(folderRemoval)
	if !ok || c.mail == nil {
		return c.completion(mapiNotSupported)
	}
	if f.shared || f.fid == 0 {
		return c.completion(mapiAccessDenied)
	}
	drop := c.op == ropDeleteFolder
	if !drop && (f.folderType == mapiSearchFolder || f.fid == c.tree.special[0]) {
		return c.completion(mapiNotSupported)
	}
	if drop && flags&4 == 0 && mapiHasChildFolders(c.tree, f.fid) {
		return append(c.result(0), 1)
	}
	if drop && f.folderType == mapiSearchFolder {
		// Search results are links. Deleting the search cannot delete its hits.
		c.deferWrite(func(ctx context.Context) uint32 {
			if err := db.DeleteMAPISearchFolder(ctx, c.user.ID, f.fid, f.parent); err != nil {
				return mapiHierarchyError(err)
			}
			c.reloadFolders(ctx)
			return 0
		})
		return c.completion(0)
	}
	type entry struct {
		folder   mapiFolder
		name     string
		messages []*storage.Message
		meta     map[uint64]uint64
	}
	var plan []entry
	for _, item := range append([]mapiFolder{f}, c.tree.children(f.fid, true)...) {
		if item.shared || item.mailbox == "" {
			return c.completion(mapiAccessDenied)
		}
		name, err := c.mapiMailboxName(c.ctx, item.mailbox)
		deleting := drop || item.fid != f.fid
		if err != nil || !safeMailPath(name) || deleting && (protectedEWSMailbox(name) || slices.Contains(c.tree.special[:], item.fid)) {
			return c.completion(mapiAccessDenied)
		}
		rows, err := c.store.ListMessages(c.ctx, item.mailbox)
		if err != nil {
			return c.completion(mapiCallFailed)
		}
		if drop && flags&1 == 0 && len(rows) > 0 {
			return append(c.result(0), 1)
		}
		e := entry{folder: item, name: name, messages: rows, meta: map[uint64]uint64{}}
		if associated || deleting {
			items, err := db.MAPIAssociatedItems(c.ctx, c.user.ID, associatedScope(item.fid), 0)
			if err != nil || len(items) > 256 {
				return c.completion(mapiCallFailed)
			}
			if drop && flags&1 == 0 && len(items) > 0 {
				return append(c.result(0), 1)
			}
			for _, a := range items {
				e.meta[a.Key] = a.Counter
			}
		}
		plan = append(plan, e)
	}
	slices.SortStableFunc(plan, func(a, b entry) int { return len(b.name) - len(a.name) })
	response := c.completion(0)
	c.effects = append(c.effects, mapiWriteEffect{answer: response, apply: func(ctx context.Context) uint32 {
		lock := c.syncLock()
		lock.Lock()
		defer lock.Unlock()
		defer c.reloadFolders(ctx)
		// A stale hierarchy must not let us empty a child which another client
		// has already moved elsewhere, or rename a new child into Trash.
		latest, err := loadMAPIFolders(ctx, c.store, c.user)
		if err != nil {
			return mapiCallFailed
		}
		if len(latest.children(f.fid, true))+1 != len(plan) {
			return mapiSyncConflict
		}
		for _, e := range plan {
			if !sameMailFolder(latest.folders[e.folder.fid], e.folder) {
				return mapiSyncConflict
			}
			if current, err := c.mapiMailboxName(ctx, e.folder.mailbox); err != nil || current != e.name {
				return mapiSyncConflict
			}
			if drop && flags&1 == 0 {
				rows, err := c.store.ListMessages(ctx, e.folder.mailbox)
				if err != nil {
					return mapiCallFailed
				}
				if len(rows) > 0 {
					response[6] = 1
					return 0
				}
			}
		}
		trash := latest.folders[latest.special[7]]
		for _, e := range plan {
			item := e.folder
			deleting := drop || item.fid != f.fid
			if !hard && deleting {
				if !drop && item.parent != f.fid || drop && item.fid != f.fid {
					continue
				}
				if mapiTreeContains(latest, trash.fid, item.fid) || mapiTreeContains(latest, item.fid, trash.fid) {
					return mapiNotSupported
				}
				if trash.mailbox == "" {
					var status uint32
					trash, status = c.ensureDeliveryFolder(ctx, trash)
					if status != 0 {
						return status
					}
				}
				if latest.childByName(trash.fid, item.name).fid != 0 {
					return mapiDuplicateName
				}
				parent, err := c.mapiMailboxName(ctx, trash.mailbox)
				if err != nil {
					return mapiAccessDenied
				}
				if code := c.renameFolder(ctx, item, e.name, parent+"/"+item.name, parent); code != 0 {
					return code
				}
				response[6] = 1
				continue
			}
			if len(e.messages) > 0 {
				if code := c.removeMail(ctx, item, e.messages, hard); code != 0 {
					return code
				}
				response[6] = 1
			}
			if len(e.meta) > 0 {
				if err := db.DeleteMAPIAssociated(ctx, c.user.ID, associatedScope(item.fid), e.meta); err != nil {
					return mapiHierarchyError(err)
				}
				response[6] = 1
			}
			if deleting {
				if err := db.DeleteMAPIEmptyMailboxes(ctx, c.user.ID, []storage.MAPIEmptyMailbox{{ID: item.mailbox, Name: e.name}}); err != nil {
					return mapiHierarchyError(err)
				}
				response[6] = 1
			}
		}
		response[6] = 0
		return 0
	}})
	return response
}
