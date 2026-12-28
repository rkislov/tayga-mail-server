// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/binary"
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
	if folder.kind != kindMail {
		return reply(mapiNotSupported)
	}
	// Private mail folders have no free/busy bits, even with IncludeFreeBusy.
	return reply(b.addHandle(output, mapiObject{kind: mapiPermissionsTableObject, logon: input.logon, folder: input.folder}))
}

func (b *mapiROPBatch) permissionRows(ctx context.Context, table mapiObject) ([]mapiObject, bool) {
	folder := b.tree.folders[table.folder]
	if folder.shared || folder.kind != kindMail || !b.folderAllowed(ctx, folder) {
		return nil, false
	}
	var rows []mapiObject
	add := func(p mapiPermission) {
		rows = append(rows, mapiObject{kind: mapiPermissionObject, folder: folder.fid, logon: table.logon, permission: &p})
	}
	add(mapiPermission{name: "Default"})
	add(mapiPermission{id: ^uint64(0), name: "Anonymous"})
	if folder.mailbox == "" {
		return rows, true
	}
	entries, err := b.store.ListMailboxACL(ctx, folder.mailbox)
	if err != nil {
		return nil, false
	}
	for _, acl := range entries {
		user, err := b.store.GetUserByID(ctx, acl.GranteeUserID)
		if err != nil || user == nil {
			return nil, false
		}
		if user.TenantID != b.user.TenantID {
			continue
		}
		e := nspiEntry{user: user}
		p := mapiPermission{id: mapiObjectID(b.user, "permission", user.ID), name: e.name(), entry: nspiPermanentID(e.dn(), e.displayType())}
		// Project only explicit IMAP grants. Do not infer folder ownership.
		for _, right := range acl.Rights {
			switch right {
			case 'l':
				p.rights |= 0x400 // FolderVisible
			case 'r':
				p.rights |= 1 // ReadAny
			case 'i':
				p.rights |= 2 // Create
			case 'k':
				p.rights |= 0x80 // CreateSubfolder
			case 't':
				if strings.ContainsRune(acl.Rights, 'e') {
					p.rights |= 0x40 // DeleteAny
				}
			}
		}
		add(p)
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
