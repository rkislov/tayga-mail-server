// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"strings"

	"github.com/tayga/tms/internal/storage"
)

func (tree *mapiFolderTree) addCollections(ctx context.Context, store storage.Driver, user *storage.User) error {
	calendars, err := store.ListCalendars(ctx, user.ID)
	if err != nil {
		return err
	}
	books, err := store.ListAddressBooks(ctx, user.ID)
	if err != nil {
		return err
	}
	notes, err := store.ListNoteFoldersForUser(ctx, user.ID)
	if err != nil {
		return err
	}
	sharedMail, err := store.ListSharedMailboxes(ctx, user.ID)
	if err != nil {
		return err
	}
	sharedCalendars, err := store.ListSharedCalendars(ctx, user.ID)
	if err != nil {
		return err
	}

	root := tree.special[3]
	shares := mapiObjectID(user, "special", "Shared folders")
	tree.defaults = make(map[collectionKind]uint64)
	for _, spec := range []struct {
		kind  collectionKind
		label string
	}{{kindCalendar, "Calendar"}, {kindContacts, "Contacts"}, {kindNotes, "Notes"}, {kindTasks, "Tasks"}} {
		fid := mapiObjectID(user, "special", spec.label)
		tree.defaults[spec.kind] = fid
		tree.folders[fid] = mapiFolder{fid: fid, parent: root, name: spec.label, kind: spec.kind, owner: user.ID}
	}
	tasks := tree.folders[tree.defaults[kindTasks]]
	tasks.collection = systemFolderID(user.ID, "tasks")
	tree.folders[tasks.fid] = tasks
	owners := make(map[string]*storage.User)
	addShare := func(folder mapiFolder) {
		owner, known := owners[folder.owner]
		if !known {
			owner, _ = mapiShareOwner(ctx, store, user, folder.owner)
			owners[folder.owner] = owner
		}
		if owner == nil || !mapiCheckFolderAccess(ctx, store, user, folder) {
			return
		}
		tree.folders[shares] = mapiFolder{fid: shares, parent: root, name: "Shared folders", owner: user.ID, shared: true}
		parent := mapiObjectID(user, "shared-owner", owner.ID)
		tree.folders[parent] = mapiFolder{fid: parent, parent: shares, name: owner.Email, owner: owner.ID, shared: true}
		folder.parent = parent
		tree.folders[folder.fid] = folder
	}
	addCollection := func(kind collectionKind, id, owner, name, label string, defaultFolder bool) {
		if label == "" {
			label = name
		}
		fid := mapiObjectID(user, "collection", id)
		if owner == user.ID && defaultFolder {
			fid = tree.defaults[kind]
		}
		folder := mapiFolder{fid: fid, parent: root, name: label, owner: owner, kind: kind, collection: id, shared: owner != user.ID}
		if folder.shared {
			addShare(folder)
		} else {
			tree.folders[fid] = folder
		}
	}
	for _, calendar := range calendars {
		if calendar.UserID == user.ID {
			addCollection(kindCalendar, calendar.ID, calendar.UserID, calendar.Name, calendar.DisplayName, calendar.Name == "default")
		}
	}
	for _, calendar := range sharedCalendars {
		if calendar.UserID != user.ID && calendar.Name != "personal" {
			addCollection(kindCalendar, calendar.ID, calendar.UserID, calendar.Name, calendar.DisplayName, false)
		}
	}
	for _, book := range books {
		if book.UserID == user.ID {
			addCollection(kindContacts, book.ID, book.UserID, book.Name, book.DisplayName, book.Name == "default")
		}
	}
	noteIDs := make(map[string]uint64)
	for _, folder := range notes {
		addCollection(kindNotes, folder.ID, folder.UserID, folder.Name, folder.DisplayName, folder.Name == "notes")
		if folder.UserID == user.ID {
			noteIDs[folder.ID] = mapiObjectID(user, "collection", folder.ID)
			if folder.Name == "notes" {
				noteIDs[folder.ID] = tree.defaults[kindNotes]
			}
		}
	}
	for _, folder := range notes {
		if id, own := noteIDs[folder.ID]; own {
			if parent, ownParent := noteIDs[folder.ParentID]; ownParent && parent != id {
				child := tree.folders[id]
				child.parent = parent
				tree.folders[id] = child
			}
		}
	}
	for _, mailbox := range sharedMail {
		if mailbox.UserID != user.ID {
			fid := mapiObjectID(user, "shared-mail", mailbox.ID)
			addShare(mapiFolder{fid: fid, name: mailbox.Name, mailbox: mailbox.ID, owner: mailbox.UserID, shared: true})
		}
	}
	return nil
}

func mapiShareOwner(ctx context.Context, store storage.Driver, actor *storage.User, id string) (*storage.User, bool) {
	owner, err := store.GetUserByID(ctx, id)
	if err != nil || owner == nil || !owner.Enabled || owner.TenantID != actor.TenantID || owner.AuthSource == "resource" {
		return nil, false
	}
	return owner, true
}

func mapiCheckFolderAccess(ctx context.Context, store storage.Driver, actor *storage.User, folder mapiFolder) bool {
	if !folder.shared {
		return folder.fid != 0
	}
	if _, ok := mapiShareOwner(ctx, store, actor, folder.owner); !ok {
		return false
	}
	switch {
	case folder.mailbox != "":
		rights, err := store.MailboxRightsForUser(ctx, folder.mailbox, actor.ID)
		return err == nil && strings.ContainsRune(rights, 'l') && strings.ContainsRune(rights, 'r')
	case folder.kind == kindCalendar:
		rights, err := store.CalendarRightsForUser(ctx, folder.collection, actor.ID)
		return err == nil && (rights == "read" || rights == "write")
	case folder.kind == kindNotes:
		rights, err := store.NoteFolderRightsForUser(ctx, folder.collection, actor.ID)
		return err == nil && (rights == "read" || rights == "write")
	default:
		return true // Synthetic branch for a shared owner.
	}
}

func (b *mapiROPBatch) folderAllowed(ctx context.Context, folder mapiFolder) bool {
	if !folder.shared {
		return folder.fid != 0
	}
	if cached, ok := b.visible[folder.fid]; ok {
		return cached
	}
	if b.visible == nil {
		b.visible = make(map[uint64]bool)
	}
	allowed := mapiCheckFolderAccess(ctx, b.store, b.user, folder)
	if allowed && folder.mailbox == "" && folder.collection == "" {
		allowed = false
		for _, child := range b.tree.folders {
			if child.parent == folder.fid && b.folderAllowed(ctx, child) {
				allowed = true
				break
			}
		}
	}
	b.visible[folder.fid] = allowed
	return allowed
}

func (b *mapiROPBatch) visibleChildren(ctx context.Context, parent uint64, depth bool) []mapiFolder {
	folders := b.tree.children(parent, depth)
	visible := folders[:0]
	for _, folder := range folders {
		if b.folderAllowed(ctx, folder) {
			visible = append(visible, folder)
		}
	}
	return visible
}
