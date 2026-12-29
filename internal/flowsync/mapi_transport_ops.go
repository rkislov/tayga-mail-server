// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"github.com/tayga/tms/internal/storage"
	"maps"
	"strings"
)

func (c *mapiCall) transportOperation() []byte {
	r, o := c.r, c.object
	var fid, mid, state uint64
	var class string
	switch c.op {
	case ropAbortSubmit:
		fid, mid = r.number(8), r.number(8)
	case ropSpoolerLockMessage:
		mid, state = r.number(8), r.number(1)
	case ropTransportNewMail:
		mid, fid = r.number(8), r.number(8)
		class = r.ascii(255)
		r.number(4)
	case ropOptionsData:
		class = r.ascii(255)
		r.number(1)
	case ropTellVersion:
		v := r.take(6)
		if r.bad || o.kind != mapiCopyObject && o.kind != mapiSyncObject {
			return c.result(mapiInvalidObject)
		}
		copy(o.fxVersion[:], v)
		c.handles[c.handle] = o
		return c.result(0)
	case ropProgress:
		r.number(1)
		if o.kind == 0 {
			return c.result(mapiInvalidObject)
		}
		// All mailbox jobs are synchronous. There is no outstanding async ROP
		// whose original reply could be returned or cancelled.
		return c.result(mapiNotSupported)
	}
	if r.bad || o.kind != mapiLogonObject {
		return c.result(mapiInvalidObject)
	}
	const notQueued = 0x80040601
	switch c.op {
	case ropSetSpooler:
		o.spooler = true
		c.handles[c.handle] = o
	case ropOptionsData:
		if !strings.EqualFold(class, "SMTP") && !strings.EqualFold(class, "EX") {
			return c.result(mapiNotSupported)
		}
		return append(c.result(0), 1, 0, 0, 0, 0)
	case ropSpoolerLockMessage:
		if !o.spooler {
			return c.result(mapiNotSupported)
		}
		if mid == 0 || state > 2 {
			return c.result(mapiInvalidParameter)
		}
		// Submit hands off to the native SMTP queue. There is no second
		// spooler copy to lock, unlock or resubmit.
		return c.result(notQueued)
	case ropAbortSubmit, ropTransportNewMail:
		if c.op == ropTransportNewMail && !o.spooler {
			return c.result(mapiNotSupported)
		}
		f := c.tree.folders[fid]
		if f.shared || f.mailbox == "" {
			return c.result(mapiNotFound)
		}
		rows, code := c.selectMail(c.ctx, f, []uint64{mid}, false)
		if code != 0 {
			return c.result(code)
		}
		if c.op == ropAbortSubmit {
			return c.result(notQueued)
		}
		if class == "" || !validMAPIClass(class) {
			return c.result(mapiInvalidParameter)
		}
		if c.notificationHub == nil {
			return c.result(mapiNotSupported)
		}
		// Only signal a persisted delivery belonging to this mailbox. Use
		// canonical flags and class instead of reflecting client-supplied data.
		c.deferWrite(func(ctx context.Context) uint32 {
			m, err := c.store.GetMessageByID(ctx, rows[0].ID)
			if err != nil || m.MailboxID != f.mailbox || storage.HasFlag(m.Flags, "\\Deleted") {
				return mapiNotFound
			}
			item := mapiNotificationObject{key: mapiNotificationKey{folder: fid, message: mid}, inbox: fid == c.tree.special[4], revision: storage.MAPIMessageRevision(m), read: storage.HasFlag(m.Flags, "\\Seen")}
			c.notificationHub.announceMail(c.user, item)
			return 0
		})
	}
	return c.result(0)
}

func (c *mapiCall) updateDeferred() []byte {
	server := c.r.take(int(c.r.number(2)))
	client := c.r.take(int(c.r.number(2)))
	if c.r.bad || len(server) == 0 || len(client) == 0 {
		return c.result(mapiInvalidParameter)
	}
	if c.object.kind != mapiLogonObject {
		return c.result(mapiInvalidObject)
	}
	// MS-OXORULE 3.2.5.4 also requires success for an empty match set.
	// Only native server-side rule actions are accepted. None creates a DAM.
	return c.result(0)
}

// Keep the normal NotificationWait checkpoint in step with an explicit
// spooler signal. Replacing the registration atomically invalidates older
// concurrent polls without holding either lock during mailbox I/O.
func (h *mapiHTTP) announceMail(user *storage.User, item mapiNotificationObject) {
	var targets []*mapiNotifications
	h.mu.Lock()
	for _, s := range h.sessions {
		if s.belongsTo(user, mapiMailboxPath) {
			targets = append(targets, &s.notifications)
		}
	}
	h.mu.Unlock()
	for _, dst := range targets {
		dst.announceMail(item)
	}
}
func (n *mapiNotifications) announceMail(item mapiNotificationObject) {
	n.mu.Lock()
	defer n.mu.Unlock()
	k := item.key
	for id, reg := range n.registrations {
		if reg.mask&mapiNotifyNewMail == 0 || reg.folder != 0 && reg.folder != k.folder || reg.message != 0 && reg.message != k.message {
			continue
		}
		if _, exists := reg.previous[k]; exists || len(n.pending) > 510 {
			continue
		}
		if reg.mask&mapiNotifyCreated != 0 {
			n.pending = append(n.pending, mapiNotification{handle: id, logon: reg.logon, flags: mapiNotifyCreated, object: item})
		}
		n.pending = append(n.pending, mapiNotification{handle: id, logon: reg.logon, flags: mapiNotifyNewMail, object: item})
		next := *reg
		next.previous = maps.Clone(reg.previous)
		next.previous[k] = item
		n.registrations[id] = &next
	}
}
