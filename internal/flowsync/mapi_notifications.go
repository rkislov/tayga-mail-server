// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/tayga/tms/internal/storage"
)

const (
	ropRegisterNotification   = 0x29
	ropNotify                 = 0x2a
	mapiNotifyNewMail         = 0x0002
	mapiNotifyCreated         = 0x0004
	mapiNotifyDeleted         = 0x0008
	mapiNotifyModified        = 0x0010
	mapiNotifySupported       = 0x001e
	mapiNotifyMaxItems        = 20000
	mapiNotifyMaxWaits        = 96
	mapiNotifyMaxRegistration = 16
)

type mapiNotificationKey struct{ folder, message uint64 }
type mapiNotificationObject struct {
	key      mapiNotificationKey
	parent   uint64
	revision string
	inbox    bool
	read     bool
	shared   bool
}
type mapiNotificationRegistration struct {
	mask     uint16
	logon    byte
	folder   uint64
	message  uint64
	previous map[mapiNotificationKey]mapiNotificationObject
}
type mapiNotification struct {
	handle uint32
	logon  byte
	flags  uint16
	object mapiNotificationObject
}

type mapiNotifications struct {
	hub           *mapiHTTP
	mu            sync.Mutex
	registrations map[uint32]*mapiNotificationRegistration
	pending       []mapiNotification
}

func (b *mapiROPBatch) registerNotification(ctx context.Context, r *mapiReader, object mapiObject) []byte {
	output, mask := int(r.number(1)), uint16(r.number(2))
	if mask&0x0400 != 0 {
		r.take(1)
	}
	scope := r.number(1)
	var folder, message uint64
	if scope == 0 {
		folder, message = r.number(8), r.number(8)
	}
	reply := func(code uint32) []byte { return mapiROPResult(ropRegisterNotification, output, code) }
	if object.kind != mapiLogonObject && object.kind != mapiFolderObject {
		return reply(mapiInvalidObject)
	}
	if mask&mapiNotifySupported == 0 {
		return reply(mapiNotSupported)
	}
	count := 0
	for _, open := range b.handles {
		if open.notification != nil {
			count++
		}
	}
	if count >= mapiNotifyMaxRegistration {
		return reply(mapiOutOfMemory)
	}
	reg := &mapiNotificationRegistration{mask: mask, logon: object.logon, folder: folder, message: message}
	tree, err := loadMAPIFolders(ctx, b.store, b.user)
	if err != nil {
		return reply(mapiCallFailed)
	}
	if scope == 0 {
		if _, ok := tree.folders[folder]; !ok {
			return reply(mapiNotFound)
		}
	}
	reg.previous, err = mapiNotificationSnapshot(ctx, b.store, b.user, tree, reg)
	if err != nil {
		return reply(mapiCallFailed)
	}
	return reply(b.addHandle(output, mapiObject{kind: mapiNotificationObjectKind, logon: object.logon, notification: reg}))
}

func mapiNotificationSnapshot(ctx context.Context, store storage.Driver, user *storage.User, tree *mapiFolderTree,
	reg *mapiNotificationRegistration,
) (map[mapiNotificationKey]mapiNotificationObject, error) {
	out := make(map[mapiNotificationKey]mapiNotificationObject)
	b := mapiROPBatch{mapiMailboxSession: mapiMailboxSession{tree: tree}, store: store, user: user}
	if err := b.loadReplicaMessages(ctx); err != nil {
		return nil, err
	}
	for _, fid := range tree.order {
		if reg.folder != 0 && reg.folder != fid {
			continue
		}
		folder := tree.folders[fid]
		if !b.folderAllowed(ctx, folder) {
			continue
		}
		key := mapiNotificationKey{folder: fid}
		out[key] = mapiNotificationObject{key: key, parent: folder.parent, revision: folder.name, shared: folder.shared}
		items, status := b.syncItems(ctx, folder, &mapiSyncContext{kind: mapiSyncContents})
		if status != 0 || len(out)+len(items) > mapiNotifyMaxItems {
			return nil, fmt.Errorf("MAPI notification snapshot unavailable")
		}
		for _, item := range items {
			if reg.message != 0 && reg.message != item.objectID {
				continue
			}
			key := mapiNotificationKey{folder: fid, message: item.objectID}
			out[key] = mapiNotificationObject{key: key, revision: item.revision, inbox: fid == tree.special[4],
				read: item.read, shared: folder.shared}
		}
	}
	return out, nil
}

func (reg *mapiNotificationRegistration) changes(handle uint32, current map[mapiNotificationKey]mapiNotificationObject, limit int) ([]mapiNotification, map[mapiNotificationKey]mapiNotificationObject) {
	var out []mapiNotification
	next := make(map[mapiNotificationKey]mapiNotificationObject, len(reg.previous))
	for key, object := range reg.previous {
		next[key] = object
	}
	add := func(flag uint16, object mapiNotificationObject) {
		if reg.mask&flag != 0 {
			out = append(out, mapiNotification{handle: handle, logon: reg.logon, flags: flag, object: object})
		}
	}
	keys := make([]mapiNotificationKey, 0, len(current)+len(reg.previous))
	for key := range current {
		keys = append(keys, key)
	}
	for key := range reg.previous {
		if _, exists := current[key]; !exists {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, func(a, b mapiNotificationKey) int {
		if a.folder < b.folder || a.folder == b.folder && a.message < b.message {
			return -1
		}
		if a == b {
			return 0
		}
		return 1
	})
	for _, key := range keys {
		eventsBefore := len(out)
		old, existed := reg.previous[key]
		item, exists := current[key]
		if reg.message != 0 && key.message != reg.message {
			continue
		}
		switch {
		case !existed:
			add(mapiNotifyCreated, item)
			if item.inbox && !item.read {
				add(mapiNotifyNewMail, item)
			}
		case !exists:
			_, parentVisible := current[mapiNotificationKey{folder: key.folder}]
			if key.message == 0 || parentVisible || !old.shared {
				add(mapiNotifyDeleted, old)
			}
		case old.revision != item.revision || old.read != item.read:
			add(mapiNotifyModified, item)
		}
		if len(out) > limit {
			out = out[:eventsBefore]
			break
		}
		if exists {
			next[key] = item
		} else {
			delete(next, key)
		}
	}
	return out, next
}

func (n mapiNotification) encode(out []byte) []byte {
	out = binary.LittleEndian.AppendUint32(append(out, ropNotify), n.handle)
	flags := n.flags
	if n.object.key.message != 0 {
		flags |= 0x8000
	}
	out = binary.LittleEndian.AppendUint16(append(out, n.logon), flags)
	out = binary.LittleEndian.AppendUint64(out, n.object.key.folder)
	if n.object.key.message != 0 {
		out = binary.LittleEndian.AppendUint64(out, n.object.key.message)
	} else if n.flags == mapiNotifyCreated || n.flags == mapiNotifyDeleted {
		out = binary.LittleEndian.AppendUint64(out, n.object.parent)
	}
	switch n.flags {
	case mapiNotifyCreated, mapiNotifyModified:
		out = binary.LittleEndian.AppendUint16(out, 0)
	case mapiNotifyNewMail:
		out = binary.LittleEndian.AppendUint32(out, 0)
		out = mapiASCII(append(out, 0), "IPM.Note")
	}
	return out
}

// Registration handles are installed only after the Execute batch has parsed
// successfully. The long poll reads immutable snapshots from a separate lock.
func (n *mapiNotifications) drain(ctx context.Context, b *mapiROPBatch, out []byte, budget int) []byte {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.registrations == nil {
		n.registrations = make(map[uint32]*mapiNotificationRegistration)
	}
	for id := range n.registrations {
		if b.handles[id].notification == nil {
			delete(n.registrations, id)
		}
	}
	for id, object := range b.handles {
		if object.notification != nil && n.registrations[id] == nil {
			n.registrations[id] = object.notification
		}
	}
	remaining := n.pending[:0]
	var visible *mapiROPBatch
	for _, event := range n.pending {
		if n.registrations[event.handle] == nil {
			continue
		}
		if event.object.shared && (event.flags != mapiNotifyDeleted || event.object.key.message != 0) {
			if visible == nil {
				tree, err := loadMAPIFolders(ctx, b.store, b.user)
				if err != nil {
					remaining = append(remaining, event)
					continue
				}
				visible = &mapiROPBatch{mapiMailboxSession: mapiMailboxSession{tree: tree}, store: b.store, user: b.user,
					cachedMessages: b.cachedMessages}
			}
			folder := visible.tree.folders[event.object.key.folder]
			if folder.fid == 0 || !visible.folderAllowed(ctx, folder) {
				continue
			}
			if folder.kind == kindCalendar && event.object.key.message != 0 && event.flags != mapiNotifyDeleted {
				// Recheck private events even after a notification has been queued.
				ids, ok := visible.pimIDsForFolder(ctx, folder)
				if !ok || !slices.ContainsFunc(ids, func(id string) bool {
					return b.messageID(id) == event.object.key.message
				}) {
					continue
				}
			}
		}
		wire := event.encode(nil)
		if len(wire) <= budget-len(out) {
			out = append(out, wire...)
		} else {
			remaining = append(remaining, event)
		}
	}
	n.pending = remaining
	return out
}

func (n *mapiNotifications) poll(ctx context.Context, store storage.Driver, user *storage.User) bool {
	n.mu.Lock()
	if len(n.pending) != 0 {
		n.mu.Unlock()
		return true
	}
	regs := make(map[uint32]*mapiNotificationRegistration, len(n.registrations))
	for id, reg := range n.registrations {
		regs[id] = reg
	}
	n.mu.Unlock()
	if len(regs) == 0 {
		return false
	}
	tree, err := loadMAPIFolders(ctx, store, user)
	if err != nil {
		return false
	}
	for id, reg := range regs {
		current, err := mapiNotificationSnapshot(ctx, store, user, tree, reg)
		if err != nil {
			continue
		}
		n.mu.Lock()
		if n.registrations[id] == reg {
			if room := 512 - len(n.pending); room > 0 {
				events, checkpoint := reg.changes(id, current, room)
				n.pending = append(n.pending, events...)
				// When the queue is full, the next poll can reconstruct
				// remaining changes from the previous snapshot.
				next := *reg
				next.previous = checkpoint
				n.registrations[id] = &next
			}
		}
		n.mu.Unlock()
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.pending) != 0
}

func (h *mapiHTTP) waitForNotification(w http.ResponseWriter, r *http.Request, user *storage.User, request []byte, start time.Time) {
	respond := func(code int, description string, wire []byte) { mapiRespond(w, r, start, code, description, wire) }
	if len(request) < 8 || !mapiValidAux(request[4:]) {
		respond(mapiInvalidBody, "invalid NotificationWait request", nil)
		return
	}
	cookie, err := r.Cookie(mapiContextCookie)
	if err != nil {
		respond(mapiMissingCookie, "session cookie required", nil)
		return
	}
	h.mu.Lock()
	s := h.sessions[cookie.Value]
	code := 0
	switch {
	case s == nil || !s.expires.After(start):
		code = mapiSessionNotFound
	case !s.belongsTo(user, mapiMailboxPath):
		code = mapiNoPrivilege
	case s.waitCancel != nil || h.notificationWaits >= mapiNotifyMaxWaits:
		code = mapiInvalidSequence
	}
	if code != 0 {
		h.mu.Unlock()
		respond(code, "notification session unavailable", nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	h.notificationWaits++
	s.waitCancel = cancel
	s.expires = start.Add(mapiIdleTimeout)
	h.mu.Unlock()

	var pending uint32
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	defer cancel()
	for {
		if s.notifications.poll(ctx, h.store, user) {
			pending = 1
			break
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
			continue
		}
		break
	}
	h.mu.Lock()
	h.notificationWaits--
	s.waitCancel = nil
	if h.sessions[cookie.Value] != s {
		if t := traceRequest(r); t != nil {
			t.MAPIWaitDisconnected = s.waitDisconnected
		}
		h.mu.Unlock()
		respond(mapiSessionNotFound, "notification session closed", nil)
		return
	}
	s.expires = time.Now().Add(mapiIdleTimeout)
	mapiSetCookie(w, mapiMailboxPath, mapiContextCookie, cookie.Value, 0)
	// NotificationWait is concurrent with Execute and cannot rotate its cookie.
	mapiExpiration(w)
	h.mu.Unlock()
	respond(0, "", mapiWords(0, 0, pending, 0))
}
