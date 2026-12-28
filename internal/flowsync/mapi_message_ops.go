// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/binary"
	"errors"
	"strings"

	"github.com/tayga/tms/internal/mailsearch"
	"github.com/tayga/tms/internal/storage"
)

// A handle is not an authorization token. Recheck delegated access at
// execution too, especially when another ROP in the batch changed an ACL.
func (b *mapiROPBatch) mailRight(ctx context.Context, f mapiFolder, need string) bool {
	if f.fid == 0 || f.mailbox == "" || f.kind != kindMail {
		return false
	}
	mb, err := b.store.GetMailboxByID(ctx, f.mailbox)
	if err != nil || mb.UserID != b.mailOwner(f) {
		return false
	}
	if !f.shared {
		return true
	}
	if _, ok := mapiShareOwner(ctx, b.store, b.user, f.owner); !ok {
		return false
	}
	rights, err := b.store.MailboxRightsForUser(ctx, f.mailbox, b.user.ID)
	if err != nil || !strings.ContainsRune(rights, 'l') || !strings.ContainsRune(rights, 'r') {
		return false
	}
	for _, ch := range need {
		if !strings.ContainsRune(rights, ch) {
			return false
		}
	}
	return true
}

func (b *mapiROPBatch) mailOwner(f mapiFolder) string {
	if f.shared {
		return f.owner
	}
	return b.user.ID
}

func (b *mapiROPBatch) selectMail(ctx context.Context, f mapiFolder, ids []uint64, all bool) ([]*storage.Message, uint32) {
	if !b.mailRight(ctx, f, "r") {
		return nil, mapiAccessDenied
	}
	if !all && len(ids) == 0 {
		return nil, mapiInvalidParameter
	}
	byID := make(map[uint64]bool, len(ids))
	for _, id := range ids {
		byID[id] = true
	}
	// The ordinary single-item path already has a native ID from the table
	// or message handle. Never rely on this cache to establish membership.
	if !all && len(ids) == 1 {
		if ref, ok := b.messages[ids[0]]; ok && ref.folder == f.fid && b.messageID(ref.id) == ids[0] {
			m, err := b.store.GetMessageByID(ctx, ref.id)
			if err != nil && !errors.Is(err, storage.ErrNotFound) {
				return nil, mapiCallFailed
			}
			if m == nil || m.MailboxID != f.mailbox || storage.HasFlag(m.Flags, "\\Deleted") {
				return nil, mapiNotFound
			}
			return []*storage.Message{m}, 0
		}
	}
	rows, err := b.store.ListMessages(ctx, f.mailbox)
	if err != nil {
		return nil, mapiCallFailed
	}
	var chosen []*storage.Message
	for _, m := range rows {
		if storage.HasFlag(m.Flags, `\Deleted`) {
			continue
		}
		if all {
			chosen = append(chosen, m)
			continue
		}
		id := b.messageID(m.ID)
		if byID[id] {
			chosen = append(chosen, m)
			delete(byID, id)
		}
	}
	if len(byID) != 0 {
		return chosen, mapiNotFound
	}
	return chosen, 0
}

const mapiNullDestination = 0x503

func (c *mapiCall) completion(code uint32) []byte { return append(c.result(code), 0) }

func (c *mapiCall) badDestination(i int, partial bool) []byte {
	out := append(c.result(mapiNullDestination), mapiWords(uint32(i))...)
	if partial {
		out = append(out, 0)
	}
	return out
}

func (c *mapiCall) messageOperation() []byte {
	r, o := c.r, c.object
	var ids []uint64
	var read, flags, mask uint32
	var copyOnly, all, associated bool
	var dst int
	single := c.op == ropSetMessageReadFlag
	switch c.op {
	case ropSetMessageReadFlag:
		_, o = c.target(int(r.number(1)))
		read = uint32(r.number(1))
		if c.object.kind != mapiFolderObject || c.object.folder != o.folder {
			return c.result(mapiInvalidObject)
		}
		if o.kind == mapiDraftObject && o.draft != nil {
			o.message = o.draft.stored
		} else if o.kind != mapiMessageObject {
			return c.result(mapiInvalidObject)
		}
		if o.message == nil {
			return c.result(mapiNotFound)
		}
		ids = []uint64{c.messageID(o.message.ID)}
	case ropSetReadFlags:
		r.number(1)
		read = uint32(r.number(1))
		ids = c.ids()
		all = len(ids) == 0
	case ropDeleteMessages, ropHardDeleteMessages:
		r.take(2)
		ids = c.ids()
	case ropEmptyFolder, ropHardDeleteMessagesAndSubfolders:
		r.number(1)
		associated = r.number(1) != 0
		all = true
	case ropMoveCopyMessages:
		dst = int(r.number(1))
		ids = c.ids()
		r.number(1)
		copyOnly = r.number(1) != 0
	case ropSetMessageStatus, ropGetMessageStatus:
		ids = []uint64{r.number(8)}
		if c.op == ropSetMessageStatus {
			flags = uint32(r.number(4))
			mask = uint32(r.number(4))
		}
		// MS-OXCROPS 2.2.6.9 uses the same reply ID for both operations.
		c.op = ropSetMessageStatus
	}
	fail := func(code uint32) []byte {
		if single || c.op == ropSetMessageStatus {
			return c.result(code)
		}
		return c.completion(code)
	}
	if r.bad {
		return fail(mapiInvalidObject)
	}
	if !single && o.kind != mapiFolderObject {
		if c.op == ropSetReadFlags || c.op == ropSetMessageStatus {
			return fail(mapiInvalidObject)
		}
		return fail(mapiNotSupported)
	}
	f := c.tree.folders[o.folder]
	if all && c.op != ropSetReadFlags {
		return c.emptyTree(f, associated, c.op == ropHardDeleteMessagesAndSubfolders, 0)
	}
	list, code := c.selectMail(c.ctx, f, ids, all)
	// A missing MID never broadens the selection. For a mixed list the
	// valid subset can still be processed (MS-OXCFOLD 3.2.5.6, .11, .12).
	partial := code == mapiNotFound && len(list) > 0
	if code != 0 && !partial {
		return fail(code)
	}
	response := c.completion(0)
	if partial {
		response[6] = 1
	}
	switch c.op {
	case ropSetMessageStatus:
		values := map[uint64]uint32{}
		old, status := c.localState(c.ctx, f.fid, localStatus, &values)
		if status != 0 {
			return fail(status)
		}
		id := ids[0]
		before := values[id]
		out := c.result(0)
		if mask != 0 {
			if f.shared {
				return fail(mapiAccessDenied)
			}
			values[id] = (before &^ mask) | (flags & mask)
			if values[id] == 0 {
				delete(values, id)
			}
			out = c.putState(f.fid, localStatus, old, values)
			if binary.LittleEndian.Uint32(out[2:]) != 0 {
				return out
			}
		}
		return append(out, mapiWords(before)...)
	case ropSetReadFlags, ropSetMessageReadFlag:
		if read&0x80 != 0 || read&4 != 0 && read&1 == 0 {
			return fail(mapiInvalidParameter)
		}
		db, ok := c.store.(mapiReadStore)
		if !ok {
			return fail(mapiNotSupported)
		}
		if !c.mailRight(c.ctx, f, "s") {
			return fail(mapiAccessDenied)
		}
		// Receipt-only requests must not mark the message as read.
		if read&0x70 != 0 {
			return fail(mapiNotSupported)
		}
		updates := make(map[string]bool, len(list))
		for _, m := range list {
			updates[m.ID] = read&4 == 0
		}
		c.effects = append(c.effects, mapiWriteEffect{answer: response, apply: func(ctx context.Context) uint32 {
			if !c.mailRight(ctx, f, "s") {
				return mapiAccessDenied
			}
			// ApplyMAPIReadStates skips absent rows during offline sync. Online
			// operations must report a message moved away by an earlier ROP.
			for id := range updates {
				m, err := c.store.GetMessageByID(ctx, id)
				if err != nil && !errors.Is(err, storage.ErrNotFound) {
					return mapiCallFailed
				}
				if m == nil || m.MailboxID != f.mailbox || storage.HasFlag(m.Flags, "\\Deleted") {
					if single {
						return mapiNotFound
					}
					delete(updates, id)
					response[6] = 1
				}
			}
			if f.shared {
				ctx = storage.WithMAPIMailActor(ctx, c.user.ID, f.owner, "")
			}
			if err := db.ApplyMAPIReadStates(ctx, c.mailOwner(f), f.mailbox, updates); err != nil {
				return mapiHierarchyError(err)
			}
			for h, obj := range c.handles {
				if obj.folder == f.fid && obj.message != nil {
					if seen, ok := updates[obj.message.ID]; ok {
						m := *obj.message
						flags := removeFlag(storage.ParseFlags(m.Flags), "\\Seen")
						if seen {
							flags = addFlag(flags, "\\Seen")
						}
						m.Flags = storage.NormalizeFlags(flags)
						obj.message = &m
						c.handles[h] = obj
					}
				}
			}
			return 0
		}})
	case ropMoveCopyMessages:
		_, to := c.target(dst)
		if to.kind == 0 {
			return c.badDestination(dst, true)
		}
		if to.kind != mapiFolderObject {
			return fail(mapiNotSupported)
		}
		dest := c.tree.folders[to.folder]
		if dest.folderType == mapiSearchFolder {
			return fail(0x460)
		}
		if dest.fid == 0 || c.mail == nil || dest.mailbox == "" && c.deliveryFolderName(dest) == "" {
			return fail(mapiAccessDenied)
		}
		if !copyOnly && c.mailOwner(dest) != c.mailOwner(f) {
			return fail(mapiAccessDenied)
		}
		if !copyOnly && dest.fid == f.fid {
			return fail(mapiInvalidParameter)
		}
		c.effects = append(c.effects, mapiWriteEffect{answer: response, apply: func(ctx context.Context) uint32 {
			if !c.mailRight(ctx, f, transferRights(copyOnly)) {
				return mapiAccessDenied
			}
			if dest.mailbox == "" {
				var code uint32
				dest, code = c.ensureDeliveryFolder(ctx, dest)
				if code != 0 {
					return code
				}
			}
			return c.transferMail(ctx, f, list, dest, copyOnly, response)
		}})
	case ropDeleteMessages, ropHardDeleteMessages:
		hard := c.op == ropHardDeleteMessages
		if !c.mailRight(c.ctx, f, deleteRights(hard)) {
			return fail(mapiAccessDenied)
		}
		c.deferWrite(func(ctx context.Context) uint32 { return c.removeMail(ctx, f, list, hard) })
	default:
		return fail(mapiNotSupported)
	}
	return response
}

// Some default folders exist in the logon before their first delivery.
// Materialize only these known roles, never a missing user folder.
func (c *mapiCall) deliveryFolderName(f mapiFolder) string {
	if f.shared || f.fid == 0 {
		return ""
	}
	switch f.fid {
	case c.tree.special[6]:
		return "Sent"
	case c.tree.special[7]:
		return "Trash"
	case c.tree.drafts:
		return "Drafts"
	}
	return ""
}

func (c *mapiCall) ensureDeliveryFolder(ctx context.Context, f mapiFolder) (mapiFolder, uint32) {
	name := c.deliveryFolderName(f)
	if name == "" || c.mail == nil {
		return f, mapiAccessDenied
	}
	path, err := c.mail.EnsureFolder(c.user.Email, name)
	if err != nil {
		return f, mapiCallFailed
	}
	mb, err := c.store.EnsureMailbox(ctx, c.user.ID, name, path)
	if err != nil {
		return f, mapiHierarchyError(err)
	}
	f.mailbox = mb.ID
	c.bindMailFolder(f.fid, mb.ID)
	return f, 0
}

func deleteRights(hard bool) string {
	if hard {
		return "te"
	}
	return "t"
}

func transferRights(copyOnly bool) string {
	if copyOnly {
		return "r"
	}
	return deleteRights(true)
}

func (c *mapiCall) removeMail(ctx context.Context, f mapiFolder, list []*storage.Message, hard bool) uint32 {
	db, ok := c.store.(mapiDeleteStore)
	if !ok || hard && c.mail == nil {
		return mapiNotSupported
	}
	if !c.mailRight(ctx, f, deleteRights(hard)) {
		return mapiAccessDenied
	}
	if f.shared {
		ctx = storage.WithMAPIMailActor(ctx, c.user.ID, f.owner, "")
	}
	if err := db.DeleteMAPIMessages(ctx, c.mailOwner(f), f.mailbox, list, hard); err != nil {
		return mapiHierarchyError(err)
	}
	for _, m := range list {
		delete(c.messages, c.messageID(m.ID))
		if hard {
			_ = c.mail.Delete(m.FilePath)
		}
	}
	return 0
}

func (c *mapiCall) transferMail(ctx context.Context, src mapiFolder, list []*storage.Message, dest mapiFolder, copyOnly bool, response []byte) uint32 {
	mb, err := c.store.GetMailboxByID(ctx, dest.mailbox)
	if err != nil || !safeMailPath(mb.Name) || mb.UserID != c.mailOwner(dest) || !copyOnly && mb.UserID != c.mailOwner(src) {
		return mapiAccessDenied
	}
	owner := c.user
	if dest.shared {
		var ok bool
		owner, ok = mapiShareOwner(ctx, c.store, c.user, dest.owner)
		if !ok {
			return mapiAccessDenied
		}
	}
	if src.shared || dest.shared {
		ctx = storage.WithMAPIMailActor(ctx, c.user.ID, c.mailOwner(src), c.mailOwner(dest))
	}
	// Preserve a partial result from selection or from creating a parent
	// folder. After a successful write, subsequent errors are partial too.
	initial := response[6]
	for _, m := range list {
		if m.MailboxID != src.mailbox || !c.mailRight(ctx, src, transferRights(copyOnly)) || !c.mailRight(ctx, dest, "i") {
			return mapiAccessDenied
		}
		current, err := c.store.GetMessageByID(ctx, m.ID)
		if err != nil || current.MailboxID != m.MailboxID || current.FilePath != m.FilePath || current.Flags != m.Flags {
			return mapiMessageChanged
		}
		raw, err := c.mail.Read(m.FilePath)
		if err != nil {
			return mapiCallFailed
		}
		if copyOnly {
			if err := storage.EnsureQuota(ctx, c.store, owner, int64(len(raw))); err != nil {
				if errors.Is(err, storage.ErrQuotaExceeded) {
					return 0x8004060c
				}
				return mapiCallFailed
			}
		}
		rel, size, err := c.mail.Deliver(owner.Email, mb.Name, raw)
		if err != nil {
			return mapiCallFailed
		}
		archived := strings.EqualFold(mb.Name, "Archive")
		if copyOnly {
			nm := &storage.Message{MailboxID: mb.ID, Size: size, Flags: m.Flags, InternalDate: m.InternalDate, FilePath: rel, MessageID: m.MessageID, Archived: archived}
			mailsearch.ApplyHeaders(nm, raw)
			var inserted *storage.Message
			inserted, err = c.store.InsertCopiedMessage(ctx, nm, m.MailboxID)
			if err == nil {
				_ = mailsearch.Index(ctx, c.store, inserted.ID, raw)
			}
		} else {
			_, err = c.store.MoveMessageContent(ctx, m, mb.ID, rel, size, archived)
			if err == nil {
				_ = c.mail.Delete(m.FilePath)
				c.rememberObject(dest.fid, m.ID)
			}
		}
		if err != nil {
			_ = c.mail.Delete(rel)
			return mapiHierarchyError(err)
		}
		response[6] = 1
	}
	response[6] = initial
	return 0
}
