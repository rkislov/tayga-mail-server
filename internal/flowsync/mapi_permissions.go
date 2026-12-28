// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/binary"
	"maps"
	"slices"
	"strings"
)

// Read-only MS-OXCPERM projection. A permissions table handle never
// grants rights to open or modify a folder, a message or the ACL.
type mapiPermission struct {
	id     uint64
	name   string
	entry  []byte
	rights uint32
}

func (b *mapiROPBatch) openPermissions(ctx context.Context, r *mapiReader, input mapiObject) []byte {
	output, flags := int(r.number(1)), r.number(1)
	reply := func(status uint32) []byte { return mapiROPResult(ropGetPermissionsTable, output, status) }
	if r.bad || flags&^2 != 0 {
		return reply(mapiInvalidParameter)
	}
	folder := b.tree.folders[input.folder]
	if input.kind != mapiFolderObject {
		return reply(mapiInvalidObject)
	}
	if folder.shared || !b.folderAllowed(ctx, folder) {
		return reply(mapiAccessDenied)
	}
	return reply(b.addHandle(output, mapiObject{kind: mapiPermissionsTableObject, includeFreeBusy: flags&2 != 0, logon: input.logon, folder: input.folder}))
}

func (b *mapiROPBatch) permissionRows(ctx context.Context, table mapiObject) ([]mapiObject, bool) {
	folder := b.tree.folders[table.folder]
	if folder.shared || !b.folderAllowed(ctx, folder) {
		return nil, false
	}
	var rows []mapiObject
	add := func(p mapiPermission) {
		rows = append(rows, mapiObject{kind: mapiPermissionObject, folder: folder.fid, logon: table.logon, permission: &p})
	}
	add(mapiPermission{name: "Default"})
	add(mapiPermission{id: ^uint64(0), name: "Anonymous"})
	rights := make(map[string]uint32)
	switch {
	case folder.kind == kindMail && folder.mailbox != "":
		entries, err := b.store.ListMailboxACL(ctx, folder.mailbox)
		if err != nil {
			return nil, false
		}
		for _, acl := range entries {
			var mask uint32
			if strings.ContainsRune(acl.Rights, 'l') {
				mask |= 0x400
			}
			if strings.ContainsRune(acl.Rights, 'r') {
				mask |= 1
			}
			if strings.ContainsRune(acl.Rights, 'i') {
				mask |= 2
			}
			if strings.ContainsRune(acl.Rights, 'k') {
				mask |= 0x80
			}
			if strings.ContainsRune(acl.Rights, 't') && strings.ContainsRune(acl.Rights, 'e') {
				mask |= 0x40
			}
			rights[acl.GranteeUserID] = mask
		}
	case folder.kind == kindCalendar && folder.collection != "":
		entries, err := b.store.ListCalendarACL(ctx, folder.collection)
		if err != nil {
			return nil, false
		}
		for _, acl := range entries {
			if mask := mapiCollectionRights(acl.Rights, table.includeFreeBusy); mask != 0 {
				rights[acl.GranteeUserID] = mask
			}
		}
	case folder.kind == kindNotes && folder.collection != "":
		entries, err := b.store.ListNoteFolderACL(ctx, folder.collection)
		if err != nil {
			return nil, false
		}
		for _, acl := range entries {
			if mask := mapiCollectionRights(acl.Rights, false); mask != 0 {
				rights[acl.GranteeUserID] = mask
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(rights)) {
		user, err := b.store.GetUserByID(ctx, id)
		if err != nil || user == nil {
			return nil, false
		}
		if user.TenantID != b.user.TenantID {
			continue
		}
		e := nspiEntry{user: user}
		add(mapiPermission{id: mapiObjectID(b.user, "permission", user.ID), name: e.name(), entry: nspiPermanentID(e.dn(), e.displayType()), rights: rights[id]})
	}
	return rows, true
}

func (p *mapiPermission) property(tag uint32) []byte {
	switch tag {
	case 0x66710014:
		return binary.LittleEndian.AppendUint64(nil, p.id)
	case 0x6672001e, 0x6672001f:
		return mapiTextProperty(uint16(tag), p.name)
	case 0x66730003:
		return mapiWords(p.rights)
	case 0x0fff0102:
		return mapiBinaryProperty(p.entry)
	case 0x0ff60102:
		return mapiBinaryProperty(binary.LittleEndian.AppendUint64(nil, p.id))
	}
	return nil
}

// Collection sharing never confers mailbox ownership or ACL editing.
func mapiCollectionRights(level string, includeFreeBusy bool) uint32 {
	const read = 0x401 // Visible and ReadAny
	var availability uint32
	if includeFreeBusy {
		availability = 0x1800
	}
	switch level {
	case "write":
		return read | 0x62 | availability // Create, EditAny, DeleteAny
	case "read":
		return read | availability
	case "freebusy":
		return availability & 0x800
	}
	return 0
}
