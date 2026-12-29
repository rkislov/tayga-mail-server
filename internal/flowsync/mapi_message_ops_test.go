// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

// Exercise the wire decoder and deferred commit using real mail files and ACLs.
func TestMAPIMailOperations(t *testing.T) {
	checkMAPIStores(t, checkMailOperations)
}

func checkMailOperations(t *testing.T, st storage.Driver, actor *storage.User, eas *easHandler) {
	ctx := t.Context()
	mail := eas.ms
	peer := standardMeetingPeer(t, ctx, st, actor, "peer")
	folder := func(u *storage.User, name string) *storage.Mailbox {
		t.Helper()
		path, err := mail.EnsureFolder(u.Email, name)
		if err != nil {
			t.Fatal(err)
		}
		mb, err := st.EnsureMailbox(ctx, u.ID, name, path)
		if err != nil {
			t.Fatal(err)
		}
		return mb
	}
	add := func(u *storage.User, mb *storage.Mailbox) *storage.Message {
		t.Helper()
		rel, size, err := mail.Deliver(u.Email, mb.Name, []byte("Subject: Test\r\n\r\nbody"))
		if err != nil {
			t.Fatal(err)
		}
		m, err := st.InsertMessage(ctx, &storage.Message{MailboxID: mb.ID, FilePath: rel, InternalDate: time.Now().UTC(), Size: size, Flags: "\\Flagged"})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	list := func(mb *storage.Mailbox, count int) []*storage.Message {
		t.Helper()
		rows, err := st.ListMessages(ctx, mb.ID)
		if err != nil || len(rows) != count {
			t.Fatalf("%s contains %d messages, want %d (err=%v)", mb.Name, len(rows), count, err)
		}
		return rows
	}
	inbox := folder(actor, "INBOX")
	target := folder(actor, "Target")
	parent := folder(actor, "Parent")
	branch := folder(actor, "Parent/Z")
	child := folder(actor, "Parent/Z/A")
	add(actor, child)
	first, second := add(actor, inbox), add(actor, inbox)
	shared := folder(peer, "Shared")
	delegated := add(peer, shared)
	grant := func(rights string) {
		t.Helper()
		if err := st.SetMailboxACL(ctx, shared.ID, actor.ID, rights); err != nil {
			t.Fatal(err)
		}
	}
	grant("lr")
	tree, err := loadMAPIFolders(ctx, st, actor)
	if err != nil {
		t.Fatal(err)
	}
	fid := func(mb *storage.Mailbox) uint64 {
		t.Helper()
		for id, f := range tree.folders {
			if f.mailbox == mb.ID {
				return id
			}
		}
		t.Fatalf("folder %s is missing", mb.Name)
		return 0
	}
	mid := func(m *storage.Message) uint64 { return mapiObjectID(actor, "message", m.ID) }
	session := mapiMailboxSession{tree: tree, handles: map[uint32]mapiObject{
		1: {kind: mapiFolderObject, folder: fid(inbox)},
		2: {kind: mapiFolderObject, folder: fid(target)},
		3: {kind: mapiMessageObject, folder: fid(inbox), message: first},
		4: {kind: mapiFolderObject, folder: fid(shared)},
		5: {kind: mapiFolderObject, folder: tree.special[3]},
		6: {kind: mapiFolderObject, folder: fid(parent)},
		7: {kind: mapiFolderObject, folder: tree.special[7]},
	}}
	handles := mapiWords(1, 2, 3, 4, 5, 6, 7)
	run := func(ops []byte) []byte {
		t.Helper()
		data := binary.LittleEndian.AppendUint16(nil, uint16(len(ops)+2))
		packet := mapiPackRPC(append(append(data, ops...), handles...))
		result := session.execute(ctx, st, mail, nil, actor, packet, 32768, time.Now(), nil)
		if len(result) < 20 {
			t.Fatalf("execute %x = %x", ops, result)
		}
		out, ok := mapiUnpackRPC(result[16 : len(result)-4])
		if !ok || len(out) < 2 {
			t.Fatalf("bad wire response %x", result)
		}
		return out[2:binary.LittleEndian.Uint16(out)]
	}
	check := func(req []byte, status uint32, partial byte) {
		t.Helper()
		expected := append(mapiROPResult(req[0], int(req[2]), status), partial)
		if got := run(req); !bytes.Equal(got, expected) {
			t.Fatalf("ROP %x = %x, want %x", req, got, expected)
		}
	}
	ids := func(prefix []byte, mids ...uint64) []byte {
		out := binary.LittleEndian.AppendUint16(prefix, uint16(len(mids)))
		for _, id := range mids {
			out = binary.LittleEndian.AppendUint64(out, id)
		}
		return out
	}
	u64 := binary.LittleEndian.AppendUint64
	check([]byte{0x11, 0, 0, 2, 1}, 0, 0)
	if got := list(inbox, 2)[0].Flags; !storage.HasFlag(got, "\\Seen") || !storage.HasFlag(got, "\\Flagged") {
		t.Fatal(got)
	}
	check(ids([]byte{0x66, 0, 0, 0, 5}, mid(first), mid(delegated)), 0, 1)
	if storage.HasFlag(list(inbox, 2)[0].Flags, "\\Seen") {
		t.Fatal("read bit remained set")
	}
	set := append(u64([]byte{0x20, 0, 0}, mid(first)), mapiWords(7, 3)...)
	get := u64([]byte{0x1f, 0, 0}, mid(first))
	if got := run(append(set, get...)); !bytes.Equal(got, []byte{0x20, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x20, 0, 0, 0, 0, 0, 3, 0, 0, 0}) {
		t.Fatalf("set/get message status = %x", got)
	}
	if got := run(get); len(got) != 10 || binary.LittleEndian.Uint32(got[6:]) != 3 {
		t.Fatalf("status was not persisted: %x", got)
	}

	// Revoke an ACL after resolving a live handle but before commit.
	seen := ids([]byte{0x66, 0, 3, 0, 1}, mid(delegated))
	check(seen, mapiAccessDenied, 0)
	grant("lrs")
	check(seen, 0, 0)
	if !storage.HasFlag(list(shared, 1)[0].Flags, "\\Seen") {
		t.Fatal("delegated read failed")
	}
	check(ids([]byte{0x91, 0, 3, 0, 0}, mid(delegated)), mapiAccessDenied, 0)
	grant("lrste")
	b := mapiROPBatch{mapiMailboxSession: session, store: st, mail: mail, user: actor, indices: handles}
	req := mapiReader{data: ids([]byte{0x91, 0, 3, 0, 0}, mid(delegated))}
	reply, status := b.operation(ctx, &req, time.Now(), 32768)
	if status != 0 || len(b.effects) != 1 {
		t.Fatalf("stage delete = %x %x", reply, status)
	}
	grant("lr")
	if code := b.effects[0].apply(ctx); code != mapiAccessDenied {
		t.Fatalf("revoked delete = %x", code)
	}
	list(shared, 1)
	check(append(ids([]byte{0x33, 0, 3, 1}, mid(delegated)), 0, 0), mapiAccessDenied, 0)
	check(append(ids([]byte{0x33, 0, 3, 1}, mid(delegated)), 0, 1), 0, 0)
	list(shared, 1)
	copied := list(target, 1)[0]
	check(append(ids([]byte{0x33, 0, 1, 3}, mid(copied)), 0, 1), mapiAccessDenied, 0)
	grant("lri")
	check(append(ids([]byte{0x33, 0, 1, 3}, mid(copied)), 0, 1), 0, 0)
	inserted := list(shared, 2)[1]
	if _, err := mail.Read(inserted.FilePath); err != nil {
		t.Fatal(err)
	}
	grant("lrte")
	check(ids([]byte{0x91, 0, 3, 0, 0}, mid(inserted)), 0, 0)
	list(shared, 1)
	check(ids([]byte{0x91, 0, 1, 0, 0}, mid(copied)), 0, 0)
	list(target, 0)
	if _, err := mail.Read(copied.FilePath); err == nil {
		t.Fatal("hard-deleted file retained")
	}

	// A missing destination has an extra uint32 field, whereas a valid
	// non-folder handle is an ordinary ecNotSupported response.
	check(append(ids([]byte{0x33, 0, 0, 2}, mid(first)), 0, 0), mapiNotSupported, 0)
	missing := append(ids([]byte{0x33, 0, 0, 7}, mid(first)), 0, 0)
	if got := run(missing); !bytes.Equal(got, []byte{0x33, 0, 3, 5, 0, 0, 7, 0, 0, 0, 0}) {
		t.Fatalf("null destination = %x", got)
	}
	// Failure on the second MIME file must not erase the first completion.
	if err := mail.Delete(second.FilePath); err != nil {
		t.Fatal(err)
	}
	check(append(ids([]byte{0x33, 0, 0, 1}, mid(first), mid(second)), 0, 0), mapiCallFailed, 1)
	if list(target, 1)[0].ID != first.ID || list(inbox, 1)[0].ID != second.ID {
		t.Fatal("wrong message moved")
	}
	check(ids([]byte{0x1e, 0, 1, 0, 0}), mapiInvalidParameter, 0)
	check(ids([]byte{0x1e, 0, 1, 0, 0}, mid(first)), 0, 0)
	deleted := list(target, 1)[0]
	if !storage.HasFlag(deleted.Flags, "\\Deleted") {
		t.Fatal("soft delete did not set IMAP flag")
	}
	if _, err := mail.Read(deleted.FilePath); err != nil {
		t.Fatal(err)
	}
	// Hidden until expunge: MAPI must count and page only visible rows,
	// even if the deleted message sorts first or the bookmark is stale.
	visible := add(actor, target)
	if err := st.UpdateMessageFlags(ctx, visible.ID, "\\DeletedExtra"); err != nil {
		t.Fatal(err)
	}
	hidden := add(actor, target)
	if err := st.UpdateMessageFlags(ctx, hidden.ID, "\\Flagged\u00a0\\dElEtEd\t$Label"); err != nil {
		t.Fatal(err)
	}
	raw, err := st.(storage.MessagePageReader).ListMessagePage(ctx, target.ID, 10, 0, true)
	if err != nil || raw.Total != 3 || len(raw.Messages) != 3 {
		t.Fatalf("unfiltered mailbox page = %+v, %v", raw, err)
	}
	view := mapiROPBatch{mapiMailboxSession: session, store: st, mail: mail, user: actor}
	box := tree.folders[fid(target)]
	if count, ok := view.messageCount(ctx, box.fid); !ok || count != 1 {
		t.Fatalf("content count = %d, %t", count, ok)
	}
	if unread := view.folderSyncProperty(ctx, box, mapiContentUnreadCount); !bytes.Equal(unread, mapiWords(1)) {
		t.Fatalf("unread = %x", unread)
	}
	for _, sort := range [][]mapiSortKey{nil, {{tag: 0x0e060040}}, {{tag: 0x0037001f}}} {
		for _, forward := range []bool{false, true} {
			table := mapiObject{kind: mapiContentsObject, folder: box.fid, sort: sort}
			if !forward {
				table.position = 3
			}
			rows, total, _, ok := view.tablePage(ctx, table, 1, forward)
			if !ok || total != 1 || len(rows) != 1 || rows[0].message.ID != visible.ID {
				t.Fatalf("visible page sort=%v forward=%t total=%d rows=%d", sort, forward, total, len(rows))
			}
		}
	}
	check([]byte{0x92, 0, 1, 0, 0}, 0, 0)
	list(target, 0)

	// Parent/Z/A sorts before Z in the hierarchy. Copy ancestors first.
	copyFolder := mapiUnicode(u64([]byte{0x36, 0, 4, 4, 0, 1, 1}, fid(parent)), "Copy")
	check(copyFolder, 0, 0)
	check(copyFolder, mapiDuplicateName, 0)
	nested, err := st.GetMailbox(ctx, actor.ID, "Copy/Z/A")
	if err != nil {
		t.Fatal(err)
	}
	list(nested, 1)
	check(u64([]byte{0x1d, 0, 4, 0x10}, fid(parent)), 0, 1)
	check(u64([]byte{0x1d, 0, 4, 0x14}, fid(parent)), 0, 1)

	// EmptyFolder was decoded before a different session moved this branch.
	// Applying the stale plan must leave the branch and its messages intact.
	stale := mapiROPBatch{mapiMailboxSession: session, store: st, mail: mail, user: actor, indices: handles}
	empty := mapiReader{data: []byte{0x92, 0, 5, 0, 0}}
	if _, status := stale.operation(ctx, &empty, time.Now(), 32768); status != 0 || len(stale.effects) != 1 {
		t.Fatalf("stage empty: %x", status)
	}
	moveBranch := func(from, to byte) []byte { return mapiUnicode(u64([]byte{0x35, 0, from, to, 0, 1}, fid(branch)), "Z") }
	check(moveBranch(5, 1), 0, 0)
	if code := stale.effects[0].apply(ctx); code != mapiSyncConflict {
		t.Fatalf("stale empty: %x", code)
	}
	if _, err := mail.Read(list(child, 1)[0].FilePath); err != nil {
		t.Fatal(err)
	}
	check(moveBranch(1, 5), 0, 0)
	list(child, 1)
	check(u64([]byte{0x1d, 0, 4, 0x15}, fid(inbox)), mapiAccessDenied, 0)
	check(u64([]byte{0x1d, 0, 4, 0x15}, fid(parent)), 0, 0)
	if _, err := st.GetMailboxByID(ctx, child.ID); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("hard-deleted child still present: %v", err)
	}
	clone := session.tree.childByName(tree.special[3], "Copy")
	check(u64([]byte{0x1d, 0, 4, 5}, clone.fid), 0, 0)
	moved, err := st.GetMailbox(ctx, actor.ID, "Trash/Copy/Z/A")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mail.Read(list(moved, 1)[0].FilePath); err != nil {
		t.Fatal(err)
	}
}

// Simulate revocation after the last preflight query has obtained the old
// rights, but before the storage method starts its write transaction.
type mapiRevokeStore struct {
	*storage.Store
	onMailbox string
	revoke    func()
}

func (s *mapiRevokeStore) MailboxRightsForUser(ctx context.Context, mailbox, user string) (string, error) {
	rights, err := s.Store.MailboxRightsForUser(ctx, mailbox, user)
	if err == nil && s.revoke != nil && mailbox == s.onMailbox {
		s.revoke()
		s.revoke = nil
	}
	return rights, err
}

func TestMAPIMailRevokeAtWrite(t *testing.T) {
	checkMAPIStores(t, checkMailRevokeAtWrite)
}

func checkMailRevokeAtWrite(t *testing.T, st storage.Driver, owner *storage.User, eas *easHandler) {
	ctx := t.Context()
	actor := standardMeetingPeer(t, ctx, st, owner, "delegate")
	db := &mapiRevokeStore{Store: st.(*storage.Store)}
	mailbox := func(name string) *storage.Mailbox {
		t.Helper()
		dir, err := eas.ms.EnsureFolder(owner.Email, name)
		if err != nil {
			t.Fatal(err)
		}
		mb, err := st.EnsureMailbox(ctx, owner.ID, name, dir)
		if err != nil {
			t.Fatal(err)
		}
		return mb
	}
	src, dst := mailbox("Source"), mailbox("Target")
	raw := []byte("Subject: Shared\r\n\r\noriginal")
	path, size, err := eas.ms.Deliver(owner.Email, src.Name, raw)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := st.InsertMessage(ctx, &storage.Message{MailboxID: src.ID, FilePath: path, Size: size})
	if err != nil {
		t.Fatal(err)
	}
	grant := func(id, rights string) {
		t.Helper()
		if err := st.SetMailboxACL(ctx, id, actor.ID, rights); err != nil {
			t.Fatal(err)
		}
	}
	grant(src.ID, "lrste")
	grant(dst.ID, "lri")
	tree, err := loadMAPIFolders(ctx, db, actor)
	if err != nil {
		t.Fatal(err)
	}
	id := func(mb *storage.Mailbox) uint64 { return mapiObjectID(actor, "shared-mail", mb.ID) }
	session := mapiMailboxSession{tree: tree, handles: map[uint32]mapiObject{
		1: {kind: mapiFolderObject, folder: id(src)},
		2: {kind: mapiFolderObject, folder: id(dst)},
	}}
	request := func(op byte, flags ...byte) []byte {
		data := append([]byte{op, 0, 0}, flags...)
		return binary.LittleEndian.AppendUint64(append(data, 1, 0), mapiObjectID(actor, "message", msg.ID))
	}
	transfer := func(copyOnly byte) []byte { return append(request(ropMoveCopyMessages, 1), 0, copyOnly) }
	for _, tc := range []struct {
		name   string
		op     []byte
		last   string
		revoke func()
	}{
		{"read delegate", request(ropSetReadFlags, 0, 1), src.ID, func() {
			if err := st.DeleteMailboxDelegate(ctx, owner.ID, actor.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{"hard delete", request(ropHardDeleteMessages, 0, 0), src.ID, func() { grant(src.ID, "lrt") }},
		{"copy source", transfer(1), dst.ID, func() { grant(src.ID, "") }},
		{"copy target", transfer(1), dst.ID, func() { grant(dst.ID, "lr") }},
		{"move source", transfer(0), dst.ID, func() { grant(src.ID, "lrt") }},
		{"move target", transfer(0), dst.ID, func() { grant(dst.ID, "lr") }},
	} {
		grant(src.ID, "lrste")
		grant(dst.ID, "lri")
		if tc.name == "read delegate" {
			grant(src.ID, "lr")
			if err := st.UpsertMailboxDelegate(ctx, &storage.MailboxDelegate{OwnerID: owner.ID, DelegateID: actor.ID, CanRead: true}); err != nil {
				t.Fatal(err)
			}
		}
		b := mapiROPBatch{mapiMailboxSession: session, store: db, mail: eas.ms, user: actor, indices: mapiWords(1, 2)}
		r := mapiReader{data: tc.op}
		reply, status := b.operation(ctx, &r, time.Now(), 32768)
		if status != 0 || r.bad || len(r.data) != 0 || len(b.effects) != 1 {
			t.Fatalf("%s staging failed: %x %x", tc.name, status, reply)
		}
		db.onMailbox, db.revoke = tc.last, tc.revoke
		if code := b.effects[0].apply(ctx); db.revoke != nil || code != mapiAccessDenied {
			t.Fatalf("%s after revocation: %#x", tc.name, code)
		}
		current, err := st.GetMessageByID(ctx, msg.ID)
		if err != nil || current.MailboxID != src.ID || current.Flags != msg.Flags || current.FilePath != path {
			t.Fatalf("%s changed original: %+v, %v", tc.name, current, err)
		}
		if rows, err := st.ListMessages(ctx, dst.ID); err != nil || len(rows) != 0 {
			t.Fatalf("%s wrote to target: %d, %v", tc.name, len(rows), err)
		}
		if content, err := eas.ms.Read(path); err != nil || !bytes.Equal(content, raw) {
			t.Fatalf("%s lost original body: %v", tc.name, err)
		}
	}
}
