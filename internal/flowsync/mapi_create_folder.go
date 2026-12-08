// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/tayga/tms/internal/storage"
)

const (
	ropCreateFolder      = 0x1c
	mapiGenericFolder    = 1
	mapiSearchFolder     = 2
	mapiInvalidParameter = 0x80070057
	mapiDuplicateName    = 0x80040604
)

type mapiOnlineFolderStore interface {
	ListMAPIPrivateFolders(context.Context, string) ([]storage.MAPIPrivateFolder, error)
	CreateMAPIOnlineFolder(context.Context, string, storage.MAPIPrivateFolder, *storage.Mailbox, string, []byte) error
}

func (b *mapiROPBatch) createFolder(ctx context.Context, r *mapiReader, object mapiObject) []byte {
	output := int(r.number(1))
	folderType := byte(r.number(1))
	wide, openExisting := r.number(1) != 0, r.number(1) != 0
	reserved := r.number(1)
	name := mapiDraftString(r, wide, 1252)
	comment := mapiDraftString(r, wide, 1252)
	if r.bad {
		return nil
	}
	reply := func(code uint32) []byte { return mapiROPResult(ropCreateFolder, output, code) }
	if output >= len(b.indices)/4 {
		return reply(mapiBadROP)
	}
	if object.kind != mapiFolderObject {
		return reply(mapiNotSupported)
	}
	if !validMAPIFolderLeaf(name) || reserved != 0 || folderType != mapiGenericFolder && folderType != mapiSearchFolder {
		return reply(mapiInvalidParameter)
	}
	parent := b.tree.folders[object.folder]
	if parent.fid == 0 {
		return reply(mapiNotFound)
	}
	if parent.shared || parent.kind != kindMail || parent.folderType == mapiSearchFolder {
		return reply(mapiAccessDenied)
	}
	if trace, _ := ctx.Value(traceKey{}).(*requestTrace); trace != nil && len(trace.MAPICreateFolders) < 16 {
		trace.MAPICreateFolders = append(trace.MAPICreateFolders, fmt.Sprintf("type=%d,open_existing=%t", folderType, openExisting))
	}

	// Reconcile changes made by other sessions before resolving the name. Once
	// this request stages a new folder, subsequent operations use that tree.
	if !b.creatingFolders {
		latest, err := loadMAPIFolders(ctx, b.store, b.user)
		if err != nil {
			return reply(mapiCallFailed)
		}
		if latest.folders[parent.fid].fid == 0 {
			return reply(mapiNotFound)
		}
		b.tree, b.visible = latest, nil
		b.creatingFolders = true
	}
	if existing := b.tree.childByName(parent.fid, name); existing.fid != 0 {
		if !openExisting {
			return reply(mapiDuplicateName)
		}
		hasRules := byte(0)
		if existing.fid == b.tree.special[4] {
			rules, err := b.inboxRuleRows(ctx)
			if err != nil {
				return reply(mapiCallFailed)
			}
			if len(rules) != 0 {
				hasRules = 1
			}
		}
		if status := b.addHandle(output, mapiObject{kind: mapiFolderObject, logon: object.logon, folder: existing.fid}); status != 0 {
			return reply(status)
		}
		return append(binary.LittleEndian.AppendUint64(reply(0), existing.fid), 1, hasRules, 0)
	}

	online, ok := b.store.(mapiOnlineFolderStore)
	if !ok {
		return reply(mapiNotSupported)
	}
	commentWire := mapiUnicode(nil, comment)
	if len(commentWire) > mapiMaxFolderPropertySize {
		return reply(mapiInvalidParameter)
	}
	if comment == "" {
		commentWire = nil
	}
	nativeID := storage.NewID()
	folder := mapiFolder{
		fid: mapiObjectID(b.user, "private folder", nativeID), parent: parent.fid,
		name: name, folderType: folderType,
	}
	var mailbox *storage.Mailbox
	parentName := parent.plannedName
	if folderType == mapiGenericFolder && (parent.fid == b.tree.special[3] || parent.mailbox != "") {
		if parent.mailbox != "" && parentName == "" {
			var err error
			parentName, err = b.mapiMailboxName(ctx, parent.mailbox)
			if err != nil {
				return reply(mapiNotFound)
			}
		}
		fullName := name
		if parentName != "" {
			fullName = parentName + "/" + name
		}
		if len(fullName) > 1024 || protectedEWSMailbox(fullName) {
			return reply(mapiAccessDenied)
		}
		if b.mail == nil {
			return reply(mapiNotSupported)
		}
		mailbox = &storage.Mailbox{ID: nativeID, UserID: b.user.ID, Name: fullName}
		folder.fid, folder.mailbox, folder.plannedName = mapiObjectID(b.user, "folder", nativeID), nativeID, fullName
	}
	if _, collision := b.tree.folders[folder.fid]; collision {
		return reply(mapiCallFailed)
	}
	if status := b.addHandle(output, mapiObject{kind: mapiFolderObject, logon: object.logon, folder: folder.fid}); status != 0 {
		return reply(status)
	}

	// Mutate only this Execute's copy. Make the folder available to a later
	// ROP in the same request, and save it after validating the whole buffer.
	tree := *b.tree
	tree.folders = maps.Clone(b.tree.folders)
	tree.folders[folder.fid] = folder
	tree.sortFolders()
	b.tree = &tree
	if len(commentWire) > 0 {
		b.stageFolderProperties(folder.fid, map[uint32][]byte{0x3004001f: commentWire})
	}
	b.effects = append(b.effects, mapiWriteEffect{apply: func(ctx context.Context) uint32 {
		status := b.persistCreatedFolder(ctx, online, folder, mailbox, parentName, commentWire)
		if status != 0 {
			delete(b.tree.folders, folder.fid)
			b.tree.sortFolders()
			for i := 0; i < len(b.indices); i += 4 {
				handle := binary.LittleEndian.Uint32(b.indices[i:])
				if b.handles[handle].folder == folder.fid {
					binary.LittleEndian.PutUint32(b.indices[i:], mapiUnusedHandle)
				}
			}
			for handle, obj := range b.handles {
				if obj.folder == folder.fid {
					delete(b.handles, handle)
				}
			}
		}
		return status
	}})
	return append(binary.LittleEndian.AppendUint64(reply(0), folder.fid), 0)
}

func (tree *mapiFolderTree) childByName(parent uint64, name string) mapiFolder {
	for _, fid := range tree.order {
		folder := tree.folders[fid]
		if folder.parent == parent && !folder.shared && strings.EqualFold(folder.name, name) {
			return folder
		}
	}
	if parent == tree.special[3] {
		switch {
		case strings.EqualFold(name, "Sent Items"):
			return tree.folders[tree.special[6]]
		case strings.EqualFold(name, "Deleted Items"):
			return tree.folders[tree.special[7]]
		}
	}
	return mapiFolder{}
}

func (b *mapiROPBatch) persistCreatedFolder(ctx context.Context, online mapiOnlineFolderStore, folder mapiFolder, mailbox *storage.Mailbox, parentName string, comment []byte) uint32 {
	lock := b.syncLock()
	lock.Lock()
	defer lock.Unlock()

	latest, err := loadMAPIFolders(ctx, b.store, b.user)
	if err != nil {
		return mapiCallFailed
	}
	if parent := latest.folders[folder.parent]; parent.fid == 0 {
		return mapiNotFound
	}
	if latest.childByName(folder.parent, folder.name).fid != 0 {
		return mapiDuplicateName
	}
	if mailbox != nil {
		mailbox.Path, err = b.mail.EnsureFolder(b.user.Email, mailbox.Name)
		if err != nil {
			return mapiCallFailed
		}
	}
	row := storage.MAPIPrivateFolder{ID: folder.fid, Parent: folder.parent, Name: folder.name, Type: folder.folderType}
	err = online.CreateMAPIOnlineFolder(ctx, b.user.ID, row, mailbox, parentName, comment)
	switch {
	case errors.Is(err, storage.ErrAlreadyExists):
		return mapiDuplicateName
	case errors.Is(err, storage.ErrNotFound):
		return mapiNotFound
	case err != nil:
		return mapiCallFailed
	default:
		return 0
	}
}
