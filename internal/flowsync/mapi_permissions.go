// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/binary"
	"maps"
	"slices"
	"strings"

	"github.com/tayga/tms/internal/storage"
)

// MS-OXCPERM projection. A permissions table handle never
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
			if strings.ContainsRune(acl.Rights, 'w') && strings.ContainsRune(acl.Rights, 's') {
				mask |= 0x20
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
		// MS-OXCPERM 2.2.7 includes the corresponding Owned bits in Any.
		rights := p.rights
		if rights&0x20 != 0 {
			rights |= 8
		}
		if rights&0x40 != 0 {
			rights |= 0x10
		}
		return mapiWords(rights)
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

type mapiACLStore interface {
	ApplyMAPIPermissions(context.Context, string, string, string, bool, []storage.MAPIPermissionChange) error
}

func permissionLevel(kind string, rights uint32, freeBusy bool) (string, bool) {
	if rights == 0 {
		return "", true
	}
	// EditOwned/DeleteOwned alone cannot safely be widened to EditAny/DeleteAny.
	if rights&0x20 != 0 {
		rights &^= 8
	}
	if rights&0x40 != 0 {
		rights &^= 0x10
	}
	if kind == "mail" {
		if rights&^0x4e3 != 0 || rights&1 != 0 && rights&0x400 == 0 {
			return "", false
		}
		var s string
		for _, flag := range []struct {
			bit   uint32
			grant string
		}{{0x400, "l"}, {1, "r"}, {2, "i"}, {0x20, "sw"}, {0x40, "te"}, {0x80, "k"}} {
			if rights&flag.bit != 0 {
				s += flag.grant
			}
		}
		return s, true
	}
	for _, level := range []string{"read", "write", "freebusy"} {
		if rights == mapiCollectionRights(level, kind == "calendar" && freeBusy) {
			return level, true
		}
	}
	return "", false
}

type mapiPermissionEdit struct {
	action byte
	id     uint64
	entry  string
	rights uint32
}

// Consume the complete request before returning an error, since the wire
// buffer may be followed by other ROPs. Reject conflicting identities and
// duplicate values before ReplaceRows can discard any current permissions.
func readPermissionEdit(r *mapiReader) (mapiPermissionEdit, bool) {
	e := mapiPermissionEdit{action: byte(r.number(1))}
	n := r.number(2)
	var hasID, hasEntry, hasRights bool
	valid := true
	for j := uint64(0); j < n && !r.bad; j++ {
		tag := uint32(r.number(4))
		v := mapiReadDraftValue(r, uint16(tag), 1252)
		if r.bad {
			return e, false
		}
		switch tag {
		case 0x66710014:
			valid = valid && !hasID
			e.id = binary.LittleEndian.Uint64(v.raw)
			hasID = true
		case 0x66730003:
			valid = valid && !hasRights
			e.rights = binary.LittleEndian.Uint32(v.raw)
			hasRights = true
		case 0x0fff0102:
			valid = valid && !hasEntry
			e.entry = string(v.raw)
			hasEntry = true
		}
	}
	switch e.action {
	case 1:
		return e, valid && e.entry != "" && !hasID && hasRights
	case 2:
		return e, valid && hasID && !hasEntry && hasRights
	case 4:
		return e, valid && hasID && n == 1
	}
	return e, false
}

func (c *mapiCall) modifyPermissions() []byte {
	r := c.r
	flags, count := r.number(1), r.number(2)
	var rows []mapiPermissionEdit
	replace, freeBusy := flags&1 != 0, flags&2 != 0
	valid := flags&^3 == 0
	for i := uint64(0); i < count && !r.bad; i++ {
		e, ok := readPermissionEdit(r)
		if !ok || replace && e.action != 1 {
			valid = false
		}
		rows = append(rows, e)
	}
	if r.bad || !valid {
		return c.result(mapiInvalidParameter)
	}
	if c.object.kind != mapiFolderObject {
		return c.result(mapiInvalidObject)
	}
	f := c.tree.folders[c.object.folder]
	if f.shared || !c.folderAllowed(c.ctx, f) {
		return c.result(mapiAccessDenied)
	}
	db, ok := c.store.(mapiACLStore)
	if !ok {
		return c.result(mapiNotSupported)
	}
	kind, id := "", f.collection
	switch f.kind {
	case kindMail:
		kind, id = "mail", f.mailbox
	case kindCalendar:
		kind = "calendar"
	case kindNotes:
		kind = "notes"
	}
	if kind == "" || id == "" {
		return c.result(mapiNotSupported)
	}
	if freeBusy && kind != "calendar" {
		return c.result(mapiInvalidParameter)
	}
	users, err := c.store.ListUsersByTenant(c.ctx, c.user.TenantID)
	if err != nil {
		return c.result(mapiCallFailed)
	}
	byID := map[uint64]*storage.User{}
	byEntry := map[string]*storage.User{}
	for _, u := range users {
		if u.ID == c.user.ID || u.TenantID != c.user.TenantID {
			continue
		}
		byID[mapiObjectID(c.user, "permission", u.ID)] = u
		if mapiVisibleDirectoryUser(c.user, u) {
			e := nspiEntry{user: u}
			byEntry[string(nspiPermanentID(e.dn(), e.displayType()))] = u
		}
	}
	var changes []storage.MAPIPermissionChange
	for _, row := range rows {
		user := byID[row.id]
		if row.action == 1 {
			user = byEntry[row.entry]
			if user == nil {
				return c.result(mapiNotFound)
			}
		} else if row.id == 0 || row.id == ^uint64(0) {
			if row.rights != 0 || row.action == 4 {
				return c.result(mapiAccessDenied)
			}
			continue
		} else if user == nil {
			continue
		}
		level, ok := permissionLevel(kind, row.rights, freeBusy)
		if !ok {
			return c.result(mapiNotSupported)
		}
		if level != "" && !mapiVisibleDirectoryUser(c.user, user) {
			return c.result(mapiAccessDenied)
		}
		changes = append(changes, storage.MAPIPermissionChange{Action: row.action, User: user.ID, Rights: level})
	}
	c.deferWrite(func(ctx context.Context) uint32 {
		if err := db.ApplyMAPIPermissions(ctx, c.user.ID, kind, id, replace, changes); err != nil {
			return mapiHierarchyError(err)
		}
		return 0
	})
	return c.result(0)
}
