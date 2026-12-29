// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func checkMAPIStores(t *testing.T, check func(*testing.T, storage.Driver, *storage.User, *easHandler)) {
	t.Helper()
	t.Run("SQLite", func(t *testing.T) {
		_, st, u, eas, _, _ := syncFixture(t)
		check(t, st, u, eas)
	})
	t.Run("Postgres", func(t *testing.T) {
		st, _ := postgresfixture.Open(t)
		_, _, u, eas, _, _ := syncFixtureWithStore(t, st, t.TempDir())
		check(t, st, u, eas)
	})
}

// Exercise Execute, including the deferred commit and the handle table kept
// across requests. The two actors never share a MAPI session.
type aclClient struct {
	t       *testing.T
	st      storage.Driver
	mail    *mailstore.Store
	actor   *storage.User
	session mapiMailboxSession
	logon   uint32
}

func newACLClient(t *testing.T, st storage.Driver, mail *mailstore.Store, actor *storage.User) *aclClient {
	t.Helper()
	c := &aclClient{t: t, st: st, mail: mail, actor: actor}
	_, c.logon = c.call(append([]byte{ropLogon, 0, 0, 1}, make([]byte, 10)...), mapiUnusedHandle, 0)
	return c
}

func (c *aclClient) call(op []byte, handle, want uint32) ([]byte, uint32) {
	c.t.Helper()
	payload := binary.LittleEndian.AppendUint16(nil, uint16(len(op)+2))
	payload = append(append(payload, op...), mapiWords(handle, mapiUnusedHandle)...)
	reply := c.session.execute(c.t.Context(), c.st, c.mail, nil, c.actor, mapiPackRPC(payload), 0x8008, time.Now(), nil)
	if len(reply) < 30 || !bytes.Equal(reply[:12], make([]byte, 12)) {
		c.t.Fatalf("Execute %x: %x", op, reply)
	}
	out, ok := mapiUnpackRPC(reply[16 : len(reply)-4])
	if !ok || len(out) < 16 || int(binary.LittleEndian.Uint16(out)) != len(out)-8 {
		c.t.Fatalf("bad ROP reply: %x", reply)
	}
	result := out[2 : len(out)-8]
	if result[0] != op[0] || binary.LittleEndian.Uint32(result[2:]) != want {
		c.t.Fatalf("ROP %x: %x, expected status %#x", op, result, want)
	}
	index := int(result[1])
	return result, binary.LittleEndian.Uint32(out[len(out)-8+index*4:])
}

func (c *aclClient) open(id uint64) uint32 {
	c.t.Helper()
	_, h := c.call(append(binary.LittleEndian.AppendUint64([]byte{ropOpenFolder, 0, 0, 1}, id), 0), c.logon, 0)
	return h
}

func aclAdd(u *storage.User, rights uint32) []byte {
	e := nspiEntry{user: u}
	row := append([]byte{1, 2, 0}, mapiWords(0x0fff0102)...)
	row = append(row, mapiBinaryProperty(nspiPermanentID(e.dn(), e.displayType()))...)
	return append(row, mapiWords(0x66730003, rights)...)
}

func aclMember(id uint64, rights uint32, remove bool) []byte {
	data := binary.LittleEndian.AppendUint64(append([]byte{2, 2, 0}, mapiWords(0x66710014)...), id)
	if remove {
		data[0], data[1] = 4, 1
		return data
	}
	return append(data, mapiWords(0x66730003, rights)...)
}

func aclModify(flags byte, rows ...[]byte) []byte {
	op := binary.LittleEndian.AppendUint16([]byte{ropModifyPermissions, 0, 0, flags}, uint16(len(rows)))
	for _, row := range rows {
		op = append(op, row...)
	}
	return op
}

func TestMAPIModifyPermissions(t *testing.T) {
	checkMAPIStores(t, checkModifyPermissions)
}

func checkModifyPermissions(t *testing.T, st storage.Driver, owner *storage.User, eas *easHandler) {
	ctx := t.Context()
	peer := standardMeetingPeer(t, ctx, st, owner, "peer")
	next := standardMeetingPeer(t, ctx, st, owner, "second")
	tenant, err := st.CreateTenant(ctx, "other")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := st.CreateDomain(ctx, tenant.ID, "other.test")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: "other@other.test", LocalPart: "other", AuthSource: "local", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	mb, err := st.EnsureMailbox(ctx, owner.ID, "Projects", eas.ms.UserRoot(owner.Email))
	if err != nil {
		t.Fatal(err)
	}
	c := newACLClient(t, st, eas.ms, owner)
	folder := c.open(mapiObjectID(owner, "folder", mb.ID))
	member := mapiObjectID(owner, "permission", peer.ID)
	assertACL := func(want string) {
		t.Helper()
		entries, err := st.ListMailboxACL(ctx, mb.ID)
		if err != nil {
			t.Fatal(err)
		}
		if want == "" && len(entries) == 0 {
			return
		}
		if len(entries) != 1 || entries[0].GranteeUserID != peer.ID || entries[0].Rights != want {
			t.Fatalf("expected peer rights %q, got %+v", want, entries)
		}
	}
	c.call(aclModify(0, aclMember(member, 0x401, false)), folder, 0)
	assertACL("")
	c.call(aclModify(0, aclAdd(peer, 0x401)), folder, 0)
	assertACL("lr")
	c.call(aclModify(1, aclMember(member, 0, true)), folder, mapiInvalidParameter)
	c.call(aclModify(1, aclAdd(next, 0x401), aclAdd(foreign, 0x401)), folder, mapiNotFound)
	c.call(aclModify(1, aclAdd(next, 0x501)), folder, mapiNotSupported)
	c.call(aclModify(0, aclAdd(next, 0x419)), folder, mapiNotSupported)
	c.call(aclModify(0, aclMember(0, 0x401, false)), folder, mapiAccessDenied)
	c.call(aclModify(0, aclMember(^uint64(0), 0x401, false)), folder, mapiAccessDenied)
	assertACL("lr")
	c.call(aclModify(0, aclMember(member, 0x47b, false)), folder, 0)
	assertACL("lriswte")
	// Verify the identity and the Editor rights as returned to a client.
	op := append([]byte{ropGetPermissionsTable, 0, 0, 1, 0, ropSetColumns, 0, 1, 0, 2, 0}, mapiWords(0x66710014, 0x66730003)...)
	result, _ := c.call(append(op, ropQueryRows, 0, 1, 0, 1, 4, 0), folder, 0)
	if !bytes.HasSuffix(result, append(binary.LittleEndian.AppendUint64(nil, member), mapiWords(0x47b)...)) {
		t.Fatalf("permission table: %x", result)
	}

	if err := st.UpsertMailboxDelegate(ctx, &storage.MailboxDelegate{OwnerID: owner.ID, DelegateID: peer.ID, CanManageMail: true}); err != nil {
		t.Fatal(err)
	}
	delegate := newACLClient(t, st, eas.ms, peer)
	shared := delegate.open(mapiObjectID(peer, "shared-mail", mb.ID))
	delegate.call(aclModify(1, aclAdd(next, 0x401)), shared, mapiAccessDenied)
	delegate.call([]byte{ropGetPermissionsTable, 0, 0, 1, 0}, shared, mapiAccessDenied)
	db := st.(mapiACLStore)
	for _, tc := range []struct{ actor, grantee string }{{peer.ID, next.ID}, {owner.ID, foreign.ID}, {owner.ID, owner.ID}} {
		err = db.ApplyMAPIPermissions(ctx, tc.actor, "mail", mb.ID, true, []storage.MAPIPermissionChange{{Action: 1, User: next.ID, Rights: "lr"}, {Action: 1, User: tc.grantee, Rights: "lr"}})
		if !errors.Is(err, storage.ErrUnauthorized) {
			t.Fatalf("unauthorized ACL replacement: %v", err)
		}
		assertACL("lriswte")
	}
	c.call(aclModify(0, aclMember(member, 0, true)), folder, 0)
	assertACL("")
	d, err := st.GetMailboxDelegate(ctx, owner.ID, peer.ID)
	if err != nil || !d.CanManageMail || d.CanSendAs || d.CanSendOnBehalf {
		t.Fatalf("folder ACL changed delegation: %+v, %v", d, err)
	}
	c.call(aclModify(1, aclAdd(peer, 0x401)), folder, 0)
	c.call(aclModify(1), folder, 0)
	assertACL("")
}

func searchSet(restriction []byte, flags uint32, folders ...uint64) []byte {
	op := binary.LittleEndian.AppendUint16([]byte{ropSetSearchCriteria, 0, 0}, uint16(len(restriction)))
	op = binary.LittleEndian.AppendUint16(append(op, restriction...), uint16(len(folders)))
	for _, fid := range folders {
		op = binary.LittleEndian.AppendUint64(op, fid)
	}
	return append(op, mapiWords(flags)...)
}

func TestMAPISearchAndRevoke(t *testing.T) {
	checkMAPIStores(t, checkSearchAndRevoke)
}

func checkSearchAndRevoke(t *testing.T, st storage.Driver, owner *storage.User, eas *easHandler) {
	ctx := t.Context()
	peer := standardMeetingPeer(t, ctx, st, owner, "peer")
	mb, err := st.EnsureMailbox(ctx, owner.ID, "Projects", eas.ms.UserRoot(owner.Email))
	if err != nil {
		t.Fatal(err)
	}
	add := func(subject string) {
		t.Helper()
		path, size, err := eas.ms.Deliver(owner.Email, mb.Name, []byte("Subject: "+subject+"\r\n\r\nbody"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = st.InsertMessage(ctx, &storage.Message{MailboxID: mb.ID, FilePath: path, Size: size, Subject: subject}); err != nil {
			t.Fatal(err)
		}
	}
	principal := newACLClient(t, st, eas.ms, owner)
	original := principal.open(mapiObjectID(owner, "folder", mb.ID))
	principal.call(aclModify(0, aclAdd(peer, 0x401)), original, 0)

	c := newACLClient(t, st, eas.ms, peer)
	source := mapiObjectID(peer, "shared-mail", mb.ID)
	shared := c.open(source)
	root := c.open(c.session.tree.special[0])
	create := func(name string) uint32 {
		t.Helper()
		op := mapiUnicode([]byte{ropCreateFolder, 0, 0, 1, mapiSearchFolder, 1, 0, 0}, name)
		_, h := c.call(append(op, 0, 0), root, 0)
		return h
	}
	live, static := create("Live"), create("Static")
	restriction := mapiUnicode(append([]byte{3}, mapiWords(1, 0x0037001f, 0x0037001f)...), "match")
	c.call(searchSet(nil, 0, source), live, searchNotInitialized)
	c.call(searchSet(restriction, 0, c.session.handles[live].folder), live, 0x490)
	c.call(searchSet(restriction, searchIndexed|searchNonIndexed, source), live, mapiInvalidParameter)
	c.call(searchSet(restriction, 0, source), live, 0)
	c.call(searchSet(restriction, searchStatic, source), static, 0)
	check := func(folder uint32, n int) {
		t.Helper()
		op := append([]byte{ropGetContentsTable, 0, 0, 1, 0, ropSetColumns, 0, 1, 0, 1, 0}, mapiWords(0x0037001f)...)
		result, _ := c.call(append(op, ropQueryRows, 0, 1, 0, 1, 9, 0), folder, 0)
		if len(result) < 26 || int(binary.LittleEndian.Uint32(result[6:])) != n || int(binary.LittleEndian.Uint16(result[24:])) != n || bytes.Count(result[26:], mapiUnicode(nil, "match")[:10]) != n {
			t.Fatalf("expected %d matches: %x", n, result)
		}
	}
	add("match one")
	add("irrelevant")
	check(live, 1)
	check(static, 0)
	c.call(searchSet(nil, searchRestart|searchStatic), static, 0)
	c.call(searchSet(nil, searchStop), live, 0)
	add("match two")
	check(live, 2)
	check(static, 1)
	reply, _ := c.call([]byte{ropGetSearchCriteria, 0, 0, 1, 1, 1}, static, 0)
	if !bytes.Equal(reply[8:len(reply)-4], binary.LittleEndian.AppendUint64(append(restriction, 0, 1, 0), source)) || binary.LittleEndian.Uint32(reply[len(reply)-4:])&0x10000 == 0 {
		t.Fatalf("stored static criteria: %x", reply)
	}
	ansi, _ := c.call([]byte{ropGetSearchCriteria, 0, 0, 0, 1, 0}, static, 0)
	expected := append(append([]byte{3}, mapiWords(1, 0x0037001e, 0x0037001e)...), []byte("match\x00")...)
	if !bytes.Equal(ansi[8:len(ansi)-4], append(expected, 0, 0, 0)) {
		t.Fatalf("ANSI restriction without folders: %x", ansi)
	}
	principal.call(aclModify(0, aclMember(mapiObjectID(owner, "permission", peer.ID), 0, true)), original, 0)
	c.call([]byte{ropGetContentsTable, 0, 0, 1, 0}, shared, mapiAccessDenied)
	check(live, 0)
	check(static, 0)
	c.call(searchSet(restriction, 0, source), live, mapiNotFound)
}

func TestMAPICollectionACL(t *testing.T) {
	checkMAPIStores(t, checkCollectionACL)
}

func checkCollectionACL(t *testing.T, st storage.Driver, owner *storage.User, eas *easHandler) {
	ctx := t.Context()
	peer := standardMeetingPeer(t, ctx, st, owner, "peer")
	calendar, err := st.GetCalendarByName(ctx, owner.ID, "default")
	if err != nil {
		t.Fatal(err)
	}
	private, err := st.EnsureCalendar(ctx, owner.ID, "personal", "Personal")
	if err != nil {
		t.Fatal(err)
	}
	notes, err := st.EnsureNoteFolder(ctx, owner.ID, "notes", "Notes")
	if err != nil {
		t.Fatal(err)
	}
	c := newACLClient(t, st, eas.ms, owner)
	cal := c.open(c.session.tree.defaults[kindCalendar])
	note := c.open(c.session.tree.defaults[kindNotes])
	privateCal := c.open(mapiObjectID(owner, "collection", private.ID))
	c.call(aclModify(2, aclAdd(peer, 0x1c7b)), privateCal, mapiAccessDenied)
	c.call(aclModify(0, aclAdd(peer, 0x800)), cal, mapiNotSupported)
	c.call(aclModify(2, aclAdd(peer, 0x800)), cal, 0)
	if rights, err := st.CalendarRightsForUser(ctx, calendar.ID, peer.ID); err != nil || rights != "freebusy" {
		t.Fatalf("free-busy: %q, %v", rights, err)
	}
	limited := newACLClient(t, st, eas.ms, peer)
	sharedCalendar := mapiObjectID(peer, "collection", calendar.ID)
	if _, found := limited.session.tree.folders[sharedCalendar]; found {
		t.Fatal("free-busy exposed a calendar")
	}
	id := mapiObjectID(owner, "permission", peer.ID)
	c.call(aclModify(2, aclMember(id, 0x1c7b, false)), cal, 0)
	c.call(aclModify(2, aclAdd(peer, 0x1c7b)), note, mapiInvalidParameter)
	c.call(aclModify(0, aclAdd(peer, 0x401)), note, 0)
	if rights, err := st.CalendarRightsForUser(ctx, calendar.ID, peer.ID); err != nil || rights != "write" {
		t.Fatalf("calendar editor: %q, %v", rights, err)
	}
	if rights, err := st.NoteFolderRightsForUser(ctx, notes.ID, peer.ID); err != nil || rights != "read" {
		t.Fatalf("notes reader: %q, %v", rights, err)
	}
	guest := newACLClient(t, st, eas.ms, peer)
	for _, fid := range []uint64{sharedCalendar, mapiObjectID(peer, "collection", notes.ID)} {
		guest.call(aclModify(1), guest.open(fid), mapiAccessDenied)
	}
	c.call(aclModify(0, aclMember(id, 0, true)), cal, 0)
	c.call(aclModify(0, aclMember(id, 0, true)), note, 0)
	if _, err := st.CalendarRightsForUser(ctx, calendar.ID, peer.ID); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("calendar access retained: %v", err)
	}
	if _, err := st.NoteFolderRightsForUser(ctx, notes.ID, peer.ID); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("notes access retained: %v", err)
	}
}

func TestMAPISharedCopyAfterMove(t *testing.T) {
	checkMAPIStores(t, checkSharedCopyAfterMove)
}

func checkSharedCopyAfterMove(t *testing.T, st storage.Driver, owner *storage.User, eas *easHandler) {
	ctx := t.Context()
	peer := standardMeetingPeer(t, ctx, st, owner, "reader")
	source, err := st.EnsureMailbox(ctx, owner.ID, "Projects", eas.ms.UserRoot(owner.Email))
	if err != nil {
		t.Fatal(err)
	}
	hidden, err := st.EnsureMailbox(ctx, owner.ID, "Personal", eas.ms.UserRoot(owner.Email))
	if err != nil {
		t.Fatal(err)
	}
	path, size, err := eas.ms.Deliver(owner.Email, source.Name, []byte("Subject: private\r\n\r\n"+string(bytes.Repeat([]byte("x"), 2048))))
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.InsertMessage(ctx, &storage.Message{MailboxID: source.ID, FilePath: path, Size: size, Subject: "private"})
	if err != nil {
		t.Fatal(err)
	}
	messages, err := st.ListMessages(ctx, source.ID)
	if err != nil || len(messages) != 1 {
		t.Fatalf("fixture %v", err)
	}
	principal := newACLClient(t, st, eas.ms, owner)
	original := principal.open(mapiObjectID(owner, "folder", source.ID))
	principal.call(aclModify(0, aclAdd(peer, 0x401)), original, 0)
	reader := newACLClient(t, st, eas.ms, peer)
	shared := reader.open(mapiObjectID(peer, "shared-mail", source.ID))
	_, h := reader.call([]byte{0x4c, 0, 0, 1, 0, 1}, shared, 0)
	first, _ := reader.call([]byte{0x4e, 0, 0, 0, 1}, h, 0)
	if len(first) <= 15 || first[6] != 1 {
		t.Fatalf("expected partial download: %x", first)
	}
	if _, err = st.MoveMessage(ctx, messages[0].ID, hidden.ID); err != nil {
		t.Fatal(err)
	}
	denied, _ := reader.call([]byte{0x4e, 0, 0, 0, 16}, h, mapiAccessDenied)
	if len(denied) > 15 {
		t.Fatal("moved message exposed in later fragment")
	}
}
