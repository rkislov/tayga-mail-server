// SPDX-License-Identifier: Apache-2.0
package flowsync_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"testing"
	"time"

	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
)

func verifyMAPISynchronization(t *testing.T, execute func([]byte) []byte, store storage.Driver, disk *mailstore.Store,
	owner *storage.User, inbox *storage.Mailbox, logon uint32, root, inboxID uint64, projectName string, shared mapiTestPIM,
) {
	t.Helper()
	ctx := t.Context()
	call := func(request []byte, handles ...uint32) ([]byte, []uint32) {
		t.Helper()
		return mapiTestROPs(t, execute(mapiTestExecuteRequest(request, 0x8008, false, handles...)))
	}
	success := func(response []byte, op byte) {
		t.Helper()
		if len(response) < 6 || response[0] != op || binary.LittleEndian.Uint32(response[2:]) != 0 {
			t.Fatalf("ROP %02x failed: %x", op, response)
		}
	}
	open := func(fid uint64) uint32 {
		t.Helper()
		request := binary.LittleEndian.AppendUint64([]byte{2, 0, 0, 1}, fid)
		response, handles := call(append(request, 0), logon, 0xffffffff)
		success(response, 2)
		return handles[1]
	}
	get := func(handle uint32) []byte {
		t.Helper()
		var result []byte
		for range 200 {
			// Small enough to split a variable-length property and force the
			// transfer to resume across individual HTTPS Execute requests.
			rops, _ := call([]byte{0x4e, 0, 0, 41, 0}, handle)
			success(rops, 0x4e)
			if len(rops) < 15 || len(rops)-15 != int(binary.LittleEndian.Uint16(rops[13:])) ||
				len(rops)-15 > 41 || rops[12] != 0 {
				t.Fatalf("invalid FastTransfer response: %x", rops)
			}
			result = append(result, rops[15:]...)
			switch binary.LittleEndian.Uint16(rops[6:]) {
			case 3:
				return result
			case 1:
				if len(rops) != 15 {
					continue
				}
			}
			t.Fatalf("FastTransfer made no progress: %x", rops)
		}
		t.Fatal("FastTransfer did not finish")
		return nil
	}
	upload := func(handle uint32, state map[uint32][]byte) {
		t.Helper()
		var rops []byte
		for tag, value := range state {
			begin := binary.LittleEndian.AppendUint32([]byte{0x75, 0, 0}, tag)
			begin = binary.LittleEndian.AppendUint32(begin, uint32(len(value)))
			rops, _ = call(begin, handle)
			success(rops, 0x75)
			for len(value) != 0 {
				n := min(11, len(value))
				chunk := binary.LittleEndian.AppendUint32([]byte{0x76, 0, 0}, uint32(n))
				rops, _ = call(append(chunk, value[:n]...), handle)
				success(rops, 0x76)
				value = value[n:]
			}
			rops, _ = call([]byte{0x77, 0, 0}, handle)
			success(rops, 0x77)
		}
	}
	configure := func(folder uint32, kind byte, state map[uint32][]byte) uint32 {
		t.Helper()
		var flags byte = 1
		var extra byte = 1
		if kind == 1 {
			flags |= 0x28
			extra = 7
		}
		request := []byte{0x70, 0, 0, 1, kind, 1, flags, 0, 0, 0, extra, 0, 0, 0, 0, 0}
		rops, handles := call(request, folder, 0xffffffff)
		success(rops, 0x70)
		handle := handles[1]
		upload(handle, state)
		return handle
	}
	release := func(handle uint32) {
		t.Helper()
		call([]byte{1, 0, 0}, handle)
	}
	syncFolder := func(folder uint32, kind byte, state map[uint32][]byte) ([]byte, map[uint32][]byte) {
		t.Helper()
		handle := configure(folder, kind, state)
		stream := get(handle)
		before, next := splitMAPITestSync(t, stream)
		response, handles := call([]byte{0x82, 0, 0, 1}, handle, 0xffffffff)
		success(response, 0x82)
		checkpoint := get(handles[1])
		if !bytes.Equal(checkpoint, stream[len(before):len(stream)-4]) {
			t.Fatalf("checkpoint differs from the end of the download")
		}
		release(handles[1])
		release(handle)
		return before, next
	}

	rootHandle := open(root)
	hierarchy, state := syncFolder(rootHandle, 2, nil)
	if !bytes.Contains(hierarchy, mapiTestUTF16(projectName)) || !bytes.Contains(hierarchy, mapiTestUTF16("Проекты отдела")) || len(state[0x40170003]) == 0 ||
		len(state[0x67960102]) == 0 || len(state[0x67d20102]) != 0 || len(state[0x67da0102]) != 0 {
		t.Fatalf("invalid hierarchy stream: %x", hierarchy)
	}
	// Cached Outlook locates its default calendar through the Inbox property
	// from the hierarchy stream and converts that EntryID to an openable FID.
	inboxHandle := open(inboxID)
	props, _ := call(mapiTestTags(0x07, 0, 0x65e00102, 0x36d00102), inboxHandle)
	success(props, 0x07)
	if len(props) != 7+2+22+2+46 || props[6] != 0 {
		t.Fatalf("invalid Inbox source key or calendar EntryID: %x", props)
	}
	cachedInbox := mapiTestFolderTransfer(t, hierarchy, props[9:31])
	tasksEntry := mapiTestSyncBinary(t, cachedInbox, 0x36d40102)
	if len(tasksEntry) != 46 {
		t.Fatalf("invalid cached Tasks EntryID: %x", tasksEntry)
	}
	entry := mapiTestSyncBinary(t, cachedInbox, 0x36d00102)
	if !bytes.Equal(entry, props[33:]) {
		t.Fatalf("cached Calendar EntryID %x differs from online %x", entry, props[33:])
	}
	converted, _ := call(append([]byte{0x44, 0, 0}, entry[22:]...), logon)
	success(converted, 0x44)
	calendarFID := binary.LittleEndian.Uint64(converted[6:])
	if calendarFID != mapiTestSyncFID(owner, "special", "Calendar") {
		t.Fatalf("converted Calendar ID %x points to a different folder", calendarFID)
	}
	calendarHandle := open(calendarFID)
	class, _ := call(mapiTestTags(0x07, 0, 0x3613001f), calendarHandle)
	success(class, 0x07)
	if class[6] != 0 || !bytes.Equal(class[7:], mapiTestUTF16("IPF.Appointment")) {
		t.Fatalf("cached Calendar EntryID resolves to the wrong class: %x", class)
	}
	release(calendarHandle)
	release(inboxHandle)
	if before, _ := syncFolder(rootHandle, 2, state); len(before) != 0 {
		t.Fatalf("unchanged hierarchy was resent: %x", before)
	}
	// Keep Outlook's checkpoint and restore the old server revision for the Inbox.
	// The next delta must repair the cache without resending the full hierarchy.
	updatedRevision, err := store.(*storage.Store).DB().ExecContext(ctx, fmt.Sprintf(`UPDATE mapi_sync_versions
		SET revision=REPLACE(revision, ':tasks-v1', '') WHERE object_id='%016x'`, inboxID))
	if err != nil {
		t.Fatal(err)
	}
	if count, err := updatedRevision.RowsAffected(); count != 1 || err != nil {
		t.Fatalf("expected one observed Inbox revision, got %d: %v", count, err)
	}
	var repaired []byte
	repaired, state = syncFolder(rootHandle, 2, state)
	if bytes.Count(repaired, []byte{3, 0, 0x12, 0x40}) != 1 {
		t.Fatalf("expected one repaired folder in the hierarchy delta: %x", repaired)
	}
	repairedInbox := mapiTestFolderTransfer(t, repaired, props[9:31])
	if !bytes.Equal(mapiTestSyncBinary(t, repairedInbox, 0x36d00102), entry) {
		t.Fatal("repair did not preserve the Calendar EntryID")
	}
	if !bytes.Equal(mapiTestSyncBinary(t, repairedInbox, 0x36d40102), tasksEntry) {
		t.Fatal("repair did not publish the Tasks EntryID")
	}
	if _, err := store.EnsureMailbox(ctx, owner.ID, "New Sync Folder", disk.UserRoot(owner.Email)); err != nil {
		t.Fatal(err)
	}
	hierarchy, _ = syncFolder(rootHandle, 2, state)
	if !bytes.Contains(hierarchy, mapiTestUTF16("New Sync Folder")) || bytes.Contains(hierarchy, mapiTestUTF16(projectName)) {
		t.Fatalf("incorrect hierarchy delta: %x", hierarchy)
	}
	if !bytes.Contains(hierarchy, mapiTestUTF16("New Sync Folder")) {
		t.Fatal("expected hierarchy update")
	}
	release(rootHandle)

	sharedFID := mapiTestSyncFID(owner, "shared-mail", shared.sharedMail)
	sharedFolder := open(sharedFID)
	data, state := syncFolder(sharedFolder, 1, nil)
	if !bytes.Contains(data, mapiTestUTF16("Shared message body")) {
		t.Fatalf("shared mailbox content missing: %x", data)
	}
	if data, _ := syncFolder(sharedFolder, 1, state); len(data) != 0 {
		t.Fatalf("unchanged shared item was resent: %x", data)
	}
	pending := configure(sharedFolder, 1, nil)
	partial, _ := call([]byte{0x4e, 0, 0, 4, 0}, pending)
	success(partial, 0x4e)
	if err := store.DeleteMailboxACL(ctx, shared.sharedMail, owner.ID); err != nil {
		t.Fatal(err)
	}
	denied, _ := call([]byte{0x4e, 0, 0, 0, 1}, pending)
	if len(denied) != 15 || binary.LittleEndian.Uint32(denied[2:]) != 0x80070005 {
		t.Fatalf("permission revocation released a shared transfer: %x", denied)
	}
	release(pending)
	release(sharedFolder)
	if err := store.SetMailboxACL(ctx, shared.sharedMail, owner.ID, "lr"); err != nil {
		t.Fatal(err)
	}
	calendarFolder := open(mapiTestSyncFID(owner, "collection", shared.calendar))
	data, _ = syncFolder(calendarFolder, 1, nil)
	if !bytes.Contains(data, mapiTestUTF16("Общая встреча")) || bytes.Contains(data, mapiTestUTF16("Личная встреча")) {
		t.Fatalf("unexpected visibility for shared calendar: %x", data)
	}
	release(calendarFolder)

	properties := append(mapiTestOpenFolder(inboxID, 0, 1), mapiTestTags(0x07, 1, 0x36d00102, 0x36d10102, 0x36d30102)...)
	properties = append(properties, 1, 0, 1)
	reply, _ := call(properties, logon, 0xffffffff)
	if len(reply) != 15+3*48 || reply[14] != 0 {
		t.Fatalf("invalid PIM folders: %x", reply)
	}
	for i, entry := range []struct{ title, detail string }{
		{"Планёрка", "Конференц-зал"},
		{"Анна Северова", "anna@example.net"},
		{"Список дел", "Проверить отчёт"},
	} {
		folder := open(mapiTestFolderFID(reply[15+i*48 : 15+(i+1)*48]))
		data, state := syncFolder(folder, 1, nil)
		if !bytes.Contains(data, mapiTestUTF16(entry.title)) || !bytes.Contains(data, mapiTestUTF16(entry.detail)) {
			t.Fatalf("missing PIM item %q in synchronization: %x", entry.title, data)
		}
		if delta, _ := syncFolder(folder, 1, state); len(delta) != 0 {
			t.Fatalf("unchanged PIM item %q was resent: %x", entry.title, delta)
		}
		release(folder)
	}

	folder := open(inboxID)
	before, state := syncFolder(folder, 1, nil)
	if !bytes.Contains(before, mapiTestUTF16("Actual message body")) ||
		!bytes.Contains(before, mapiTestUTF16("test.bin")) || len(state[0x67d20102]) == 0 {
		t.Fatalf("initial synchronization omitted content or read state: %x", before)
	}
	release(folder)
	folder = open(inboxID)
	if before, _ := syncFolder(folder, 1, state); len(before) != 0 {
		t.Fatalf("unchanged mailbox was resent: %x", before)
	}

	const newSubject = "Arrived while offline"
	raw := []byte("From: peer@example.test\r\nTo: one@example.test\r\nSubject: " + newSubject + "\r\n\r\nNew body")
	path, size, err := disk.Deliver(owner.Email, "INBOX", raw)
	if err != nil {
		t.Fatal(err)
	}
	inserted, err := store.InsertMessage(ctx, &storage.Message{
		MailboxID: inbox.ID, FilePath: path, Size: size, Subject: newSubject, InternalDate: time.Now().UTC(),
		Flags: `\Flagged`,
	})
	if err != nil {
		t.Fatal(err)
	}
	before, state = syncFolder(folder, 1, state)
	if !bytes.Contains(before, mapiTestUTF16(newSubject)) || bytes.Contains(before, mapiTestUTF16("test.bin")) ||
		len(before) < 34 || binary.LittleEndian.Uint32(before[4:]) != 0x65e00102 ||
		binary.LittleEndian.Uint32(before[8:]) != 22 {
		t.Fatalf("wrong delta for a single new message: %x", before)
	}
	key := before[12:34]
	result, handles := call([]byte{0x7e, 0, 0, 1, 1}, folder, 0xffffffff)
	success(result, 0x7e)
	collector := handles[1]
	request := binary.LittleEndian.AppendUint16([]byte{0x80, 0, 0}, 25)
	request = binary.LittleEndian.AppendUint16(request, 22)
	request = append(append(request, key...), 1)

	// A malformed following ROP cannot commit the earlier read-state write.
	invalid := execute(mapiTestExecuteRequest(append(bytes.Clone(request), 0x01), 0x8008, false, collector))
	if len(invalid) != 8 || binary.LittleEndian.Uint32(invalid) != 0x4b6 {
		t.Fatalf("malformed chained request: %x", invalid)
	}
	message, err := store.GetMessageByID(ctx, inserted.ID)
	if err != nil || storage.HasFlag(message.Flags, `\Seen`) {
		t.Fatalf("invalid batch applied a read state: %v, %v", message, err)
	}

	result, _ = call(request, collector)
	success(result, 0x80)
	release(collector)
	message, err = store.GetMessageByID(ctx, inserted.ID)
	if err != nil || !storage.HasFlag(message.Flags, `\Seen`) || !storage.HasFlag(message.Flags, `\Flagged`) {
		t.Fatalf("import did not preserve existing flags: %v, %v", message, err)
	}
	before, state = syncFolder(folder, 1, state)
	if len(before) < 13 || binary.LittleEndian.Uint32(before) != 0x402f0003 ||
		binary.LittleEndian.Uint32(before[4:]) != 0x402d0102 || bytes.Contains(before, mapiTestUTF16(newSubject)) {
		t.Fatalf("read-only update resent a message or missed the read set: %x", before)
	}
	if err := store.DeleteMessage(ctx, inserted.ID); err != nil {
		t.Fatal(err)
	}
	before, state = syncFolder(folder, 1, state)
	if len(before) < 13 || binary.LittleEndian.Uint32(before) != 0x40130003 ||
		binary.LittleEndian.Uint32(before[4:]) != 0x67e50102 {
		t.Fatalf("missing deletions from the synchronization stream: %x", before)
	}
	if before, _ = syncFolder(folder, 1, state); len(before) != 0 {
		t.Fatalf("acknowledged deletion repeated: %x", before)
	}
	release(folder)

	book, err := store.EnsureAddressBook(ctx, owner.ID, "cached", "Cached contacts")
	if err != nil {
		t.Fatal(err)
	}
	contact, err := store.UpsertAddressObject(ctx, &storage.AddressObject{
		AddressBookID: book.ID, UID: "cached-test", HrefName: "cached-test.vcf",
		Data: "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:cached-test\r\nFN:Original contact\r\nEND:VCARD\r\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	rootHandle = open(root)
	// Refresh the session tree with the newly created address book.
	syncFolder(rootHandle, 2, nil)
	release(rootHandle)
	contactFolder := open(mapiTestSyncFID(owner, "collection", book.ID))
	data, state = syncFolder(contactFolder, 1, nil)
	source := mapiTestSyncBinary(t, data, 0x65e00102)
	change := mapiTestSyncBinary(t, data, 0x65e20102)
	predecessors := mapiTestSyncBinary(t, data, 0x65e30102)
	addBinary := func(out []byte, tag uint32, value []byte) []byte {
		out = binary.LittleEndian.AppendUint32(out, tag)
		out = binary.LittleEndian.AppendUint16(out, uint16(len(value)))
		return append(out, value...)
	}
	makeChange := func(branch byte, flags byte) []byte {
		incoming := append(bytes.Repeat([]byte{branch}, 16), 0, 0, 0, 0, 0, 1)
		rop := addBinary([]byte{0x72, 0, 0, 1, flags, 4, 0}, 0x65e00102, source)
		rop = binary.LittleEndian.AppendUint32(rop, 0x30080040)
		rop = binary.LittleEndian.AppendUint64(rop, 134000000000000000)
		rop = addBinary(rop, 0x65e20102, incoming)
		return addBinary(rop, 0x65e30102, predecessors)
	}
	result, handles = call([]byte{0x7e, 0, 0, 1, 1}, contactFolder, 0xffffffff)
	success(result, 0x7e)
	contactCollector := handles[1]
	saveContact := func(rop []byte, name string) {
		t.Helper()
		result, handles := call(rop, contactCollector, 0xffffffff)
		success(result, 0x72)
		if len(result) != 14 || handles[1] == 0xffffffff {
			t.Fatalf("bad import response: %x", result)
		}
		save := append(mapiTestTaggedText(1, 0x0037001f, name), 0x0c, 0, 0, 1, 2)
		result, _ = call(save, contactCollector, handles[1])
		success(result, 0x0a)
		if len(result) < 14 {
			t.Fatalf("missing save response: %x", result)
		}
		success(result[8:], 0x0c)
		release(handles[1])
	}
	first := makeChange(0x10, 0x40)
	saveContact(first, "Offline contact")
	saved, err := store.GetAddressObjectByID(ctx, contact.ID)
	if err != nil || !bytes.Contains([]byte(saved.Data), []byte("Offline contact")) {
		t.Fatalf("offline edit not saved: %v, %v", saved, err)
	}
	result, _ = call(first, contactCollector, 0xffffffff)
	if len(result) != 6 || binary.LittleEndian.Uint32(result[2:]) != 0x80040801 {
		t.Fatalf("lost response retry was not recognized: %x", result)
	}
	result, _ = call(makeChange(0x20, 0x40), contactCollector, 0xffffffff)
	if len(result) != 6 || binary.LittleEndian.Uint32(result[2:]) != 0x80040802 {
		t.Fatalf("stale upload did not report conflict: %x", result)
	}
	conflicting := makeChange(0x20, 0)
	saveContact(conflicting, "Conflicting contact")
	result, _ = call(conflicting, contactCollector, 0xffffffff)
	if len(result) != 6 || binary.LittleEndian.Uint32(result[2:]) != 0x80040801 {
		t.Fatalf("conflict copy was not idempotent: %x", result)
	}
	contacts, err := store.ListAddressObjects(ctx, book.ID)
	if err != nil || len(contacts) != 2 {
		t.Fatalf("expected the server version and one offline copy: %v, %v", contacts, err)
	}
	delta, checkpoint := syncFolder(contactFolder, 1, state)
	if !bytes.Contains(delta, mapiTestUTF16("Offline contact")) ||
		!bytes.Contains(delta, mapiTestUTF16("Конфликт синхронизации — Conflicting contact")) ||
		bytes.Contains(mapiTestSyncBinary(t, delta, 0x65e20102), change) {
		t.Fatalf("incorrect conflict delta: %x", delta)
	}

	deleteContact := binary.LittleEndian.AppendUint32([]byte{0x74, 0, 0, 2, 1, 0}, 0x00001102)
	deleteContact = binary.LittleEndian.AppendUint32(deleteContact, 1)
	deleteContact = binary.LittleEndian.AppendUint16(deleteContact, uint16(len(source)))
	deleteContact = append(deleteContact, source...)
	upload(contactCollector, state)
	result, _ = call(deleteContact, contactCollector)
	if len(result) != 6 || binary.LittleEndian.Uint32(result[2:]) != 0x80040802 {
		t.Fatalf("offline deletion must protect a newer version: %x", result)
	}
	upload(contactCollector, checkpoint)
	result, _ = call(deleteContact, contactCollector)
	success(result, 0x74)
	result, _ = call(deleteContact, contactCollector)
	success(result, 0x74)
	deleted, _ := syncFolder(contactFolder, 1, checkpoint)
	if len(deleted) < 8 || binary.LittleEndian.Uint32(deleted) != 0x40130003 {
		t.Fatalf("offline deletion did not synchronize: %x", deleted)
	}
	release(contactCollector)
	release(contactFolder)
}

func mapiTestSyncFID(user *storage.User, kind, id string) uint64 {
	digest := sha256.Sum256([]byte(user.TenantID + "\x00" + user.ID + "\x00" + kind + "\x00" + id))
	return binary.LittleEndian.Uint64(digest[:])&0xffffffffffff0000 | 1
}

func mapiTestSyncBinary(t *testing.T, data []byte, tag uint32) []byte {
	t.Helper()
	at := bytes.Index(data, binary.LittleEndian.AppendUint32(nil, tag))
	if at < 0 || len(data)-at < 8 {
		t.Fatalf("missing property %x in %x", tag, data)
	}
	size := int(binary.LittleEndian.Uint32(data[at+4:]))
	if size > len(data)-at-8 {
		t.Fatalf("malformed property %x", tag)
	}
	return data[at+8 : at+8+size]
}

func splitMAPITestSync(t *testing.T, stream []byte) ([]byte, map[uint32][]byte) {
	t.Helper()
	at := bytes.LastIndex(stream, []byte{3, 0, 0x3a, 0x40})
	if at < 0 || len(stream)-at < 12 {
		t.Fatalf("missing ICS state: %x", stream)
	}
	state := make(map[uint32][]byte)
	data := stream[at+4:]
	for len(data) >= 8 {
		tag := binary.LittleEndian.Uint32(data)
		if tag == 0x403b0003 {
			if len(data) != 8 || binary.LittleEndian.Uint32(data[4:]) != 0x40140003 {
				t.Fatalf("missing ICS stream terminator: %x", data)
			}
			return stream[:at], state
		}
		size := int(binary.LittleEndian.Uint32(data[4:]))
		if size > len(data)-8 {
			t.Fatalf("bad state property size %d in %x", size, data)
		}
		state[tag] = data[8 : 8+size]
		data = data[8+size:]
	}
	t.Fatalf("incomplete ICS state: %x", stream[at:])
	return nil, nil
}
