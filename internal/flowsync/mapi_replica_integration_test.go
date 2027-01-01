// SPDX-License-Identifier: Apache-2.0
package flowsync_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
)

func verifyMAPIOfflineReplica(t *testing.T, execute func([]byte) []byte, store storage.Driver,
	disk *mailstore.Store, owner *storage.User, logon uint32, root, inbox uint64,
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
			t.Fatalf("cached ROP %02x failed: %x", op, response)
		}
	}
	release := func(handle uint32) { call([]byte{1, 0, 0}, handle) }
	open := func(fid uint64) uint32 {
		t.Helper()
		out, handles := call(mapiTestOpenFolder(fid, 0, 1), logon, mapiTestUnused)
		success(out, 2)
		return handles[1]
	}
	collector := func(folder uint32, contents byte) uint32 {
		t.Helper()
		out, handles := call([]byte{0x7e, 0, 0, 1, contents}, folder, mapiTestUnused)
		success(out, 0x7e)
		return handles[1]
	}
	getState := func(folder uint32, kind byte, initial map[uint32][]byte) ([]byte, map[uint32][]byte) {
		t.Helper()
		flags, extra := byte(1), byte(1)
		if kind == 1 {
			flags |= 0x28
			extra = 7
		}
		request := []byte{0x70, 0, 0, 1, kind, 1, flags, 0, 0, 0, extra, 0, 0, 0, 0, 0}
		out, handles := call(request, folder, mapiTestUnused)
		success(out, 0x70)
		stream := handles[1]
		mapiTestUploadCheckpoint(t, call, stream, initial)
		var data []byte
		for range 200 {
			out, _ := call([]byte{0x4e, 0, 0, 0, 8}, stream)
			success(out, 0x4e)
			data = append(data, out[15:]...)
			if binary.LittleEndian.Uint16(out[6:]) == 3 {
				release(stream)
				return splitMAPITestSync(t, data)
			}
		}
		t.Fatal("cached transfer never completed")
		return nil, nil
	}
	allocation := binary.LittleEndian.AppendUint32([]byte{0x7f, 0, 0}, 16)
	reply, _ := call(allocation, logon)
	success(reply, 0x7f)
	if len(reply) != 28 {
		t.Fatalf("wrong replica allocation: %x", reply)
	}
	guid := bytes.Clone(reply[6:22])
	var counterBytes [8]byte
	copy(counterBytes[2:], reply[22:])
	first := binary.BigEndian.Uint64(counterBytes[:])
	key := func(offset uint64) []byte {
		return append(bytes.Clone(guid), binary.BigEndian.AppendUint64(nil, first+offset)[2:]...)
	}
	id := func(offset uint64) uint64 {
		var data [8]byte
		data[0] = 1
		copy(data[2:], key(offset)[16:])
		return binary.LittleEndian.Uint64(data[:])
	}
	foreignCK := func(iteration byte) []byte {
		return append(bytes.Repeat([]byte{0x53}, 16), 0, 0, 0, 0, 0, iteration)
	}

	// Outlook uses an associated item for private views. Upload,
	// reload, save, retry and download without creating a visible item.
	checkView := func(fid, offset uint64, revision byte) {
		t.Helper()
		f := open(fid)
		c := collector(f, 1)
		// Outlook uses a 16-byte namespace and a four-byte local identifier.
		// Its ChangeKey is independent of the store's six-byte change number.
		ck := append(bytes.Repeat([]byte{0x53}, 16), 0, 0, 0, revision)
		change := mapiTestReplicaChange(key(offset), ck, nil)
		const modified = 134000000000001237
		binary.LittleEndian.PutUint64(change[7+4+2+22+4:], modified)
		change[4] = 0x10
		request := append(bytes.Clone(change), 0x10, 0, 1, 0, 0)
		result, h := call(request, c, mapiTestUnused)
		success(result, 0x72)
		success(result[14:], 0x10)
		setClass, _ := call(mapiTestTaggedText(1, 0x001a001f, "IPM.Microsoft.FolderDesign.NamedView"), c, h[1])
		success(setClass, 0x0a)
		props := mapiTestTaggedText(1, 0x0037001f, "private-folder-view")
		// Outlook reads the associated item immediately after SaveChangesMessage
		// in the same ROP batch, before releasing the handle.
		save := append(props, 0x0c, 0, 0, 1, 2)
		read := mapiTestTags(0x07, 1, 0x67aa000b, 0x0ffe0003, 0x0037001f, 0x65e20102, 0x30080040, 0x65e30102)
		result, _ = call(append(save, read...), c, h[1])
		success(result, 0x0a)
		success(result[8:], 0x0c)
		got := result[8+15:]
		success(got, 0x07)
		// The key must match the committed revision and the subsequent download.
		changeKey := func() []byte {
			t.Helper()
			versions := store.(interface {
				MAPISyncObserved(context.Context, string, string, uint64) (storage.MAPISyncObserved, error)
			})
			current, err := versions.MAPISyncObserved(ctx, owner.ID, fmt.Sprintf("fai:1:%016x", fid), first+offset)
			if err != nil || current.Counter == 0 {
				t.Fatal("missing view revision", err)
			}
			return append(bytes.Clone(guid), binary.BigEndian.AppendUint64(nil, current.Counter)[2:]...)
		}
		if bytes.Equal(ck, changeKey()) {
			t.Fatal("foreign CK replaced by internal CN")
		}
		want := append([]byte{0, 1, 5, 0, 0, 0}, mapiTestUTF16("private-folder-view")...)
		want = append(append(want, byte(len(ck)), 0), ck...)
		meta := 6 + len(want)
		if len(got) <= meta+10 || binary.LittleEndian.Uint64(got[meta:]) != modified ||
			int(binary.LittleEndian.Uint16(got[meta+8:])) != len(got)-meta-10 || !bytes.Equal(got[meta+10:], append([]byte{byte(len(ck))}, ck...)) {
			t.Fatalf("imported FAI CK, FILETIME or predecessor list changed: %x", got)
		}
		if !bytes.Equal(got[6:meta], want) || binary.LittleEndian.Uint64(result[15:]) != id(offset) {
			t.Fatalf("associated properties after save: %x, want %x", got, want)
		}
		again, _ := call(read, c, h[1])
		if !bytes.Equal(again, got) {
			t.Fatalf("key changed on same handle: %x", again)
		}
		release(h[1])
		reopen := func(folder uint64, flags byte) ([]byte, []uint32) {
			req := binary.LittleEndian.AppendUint64([]byte{3, 0, 0, 1, 0xff, 0x0f}, folder)
			return call(binary.LittleEndian.AppendUint64(append(req, flags), id(offset)), logon, mapiTestUnused)
		}
		for _, attempt := range []struct {
			folder uint64
			flags  byte
		}{{root, 0}, {fid, 4}} {
			out, _ := reopen(attempt.folder, attempt.flags)
			if len(out) != 6 || binary.LittleEndian.Uint32(out[2:]) != 0x8004010f {
				t.Fatalf("unexpected access to view: %x", out)
			}
		}
		opened, handles := reopen(fid, 0)
		success(opened, 3)
		again, _ = call(read, logon, handles[1])
		if !bytes.Equal(again, got) {
			t.Fatalf("wrong reopened properties: %x", again)
		}
		denied, _ := call(save, logon, handles[1])
		if len(denied) != 12 || binary.LittleEndian.Uint32(denied[2:]) != 0x80070005 || binary.LittleEndian.Uint32(denied[8:]) != 0x80070005 {
			t.Fatalf("write through read-only view handle: %x", denied)
		}
		verifyViewCopy(t, call, handles[1], f, ck)
		retry, _ := call(change, c, mapiTestUnused)
		if len(retry) != 6 || binary.LittleEndian.Uint32(retry[2:]) != 0x80040801 {
			t.Fatalf("associated retry: %x", retry)
		}
		setup, syncHandles := call([]byte{0x70, 0, 0, 1, 1, 1, 0x11, 0, 0, 0, 1, 0, 0, 0, 0, 0}, f, mapiTestUnused)
		success(setup, 0x70)
		data, _ := call([]byte{0x4e, 0, 0, 0, 8}, syncHandles[1])
		success(data, 0x4e)
		if !bytes.Contains(data, mapiTestUTF16("private-folder-view")) || !bytes.Contains(data, key(offset)) || !bytes.Contains(data, ck) {
			t.Fatal("missing associated item or change key")
		}
		release(syncHandles[1])
		visible, _ := getState(f, 1, nil)
		if bytes.Contains(visible, mapiTestUTF16("private-folder-view")) {
			t.Fatal("metadata appeared in mail")
		}

		// A second offline client sends a full replacement. It has seen the
		// first foreign CK, but never saw the store's internal counter.
		secondCK := append(bytes.Repeat([]byte{0x54}, 16), 0, 0, 0, 4)
		previous := append([]byte{byte(len(ck))}, ck...)
		second := mapiTestReplicaChange(key(offset), secondCK, previous)
		second[4] = 0x10
		reply, openedSecond := call(second, c, mapiTestUnused)
		success(reply, 0x72)
		replacement := mapiTestTaggedText(1, 0x001a001f, "IPM.Microsoft.FolderDesign.NamedView")
		replacement = append(replacement, 0x0c, 0, 0, 1, 2)
		reply, _ = call(replacement, c, openedSecond[1])
		success(reply, 0x0a)
		success(reply[8:], 0x0c)
		release(openedSecond[1])
		reopened, version := reopen(fid, 0)
		success(reopened, 3)
		reply, _ = call(mapiTestTags(7, 1, 0x65e20102, 0x65e30102, 0x0037001f), logon, version[1])
		success(reply, 7)
		expectedPCL := append(bytes.Clone(previous), append([]byte{byte(len(secondCK))}, secondCK...)...)
		wanted := append([]byte{1, 0, byte(len(secondCK)), 0}, secondCK...)
		wanted = append(wanted, 0, byte(len(expectedPCL)), 0)
		wanted = append(wanted, expectedPCL...)
		wanted = append(wanted, 0x0a, 0x0f, 1, 4, 0x80)
		if !bytes.Equal(reply[6:], wanted) {
			t.Fatalf("incorrect replacement state: %x", reply)
		}
		release(version[1])
		retry, _ = call(second, c, mapiTestUnused)
		if len(retry) != 6 || binary.LittleEndian.Uint32(retry[2:]) != 0x80040801 {
			t.Fatalf("second upload replay: %x", retry)
		}

		// Two clients editing the same view. The stale save and its immediate
		// key read must both fail, without returning the other client's key.
		opened, firstEdit := reopen(fid, 1)
		success(opened, 3)
		opened, staleEdit := reopen(fid, 3)
		success(opened, 3)
		update := append(mapiTestTaggedText(1, 0x0037001f, "updated-view"), 0x0c, 0, 0, 1, 2)
		update = append(update, mapiTestTags(0x07, 1, 0x65e20102)...)
		row, _ := call(update, logon, firstEdit[1])
		success(row, 0x0a)
		success(row[8:], 0x0c)
		success(row[23:], 0x07)
		latest := changeKey()
		if bytes.Equal(latest, ck) || !bytes.Equal(row[29:], append([]byte{0, 22, 0}, latest...)) {
			t.Fatalf("wrong key on view update: %x", row)
		}
		conflict, _ := call(append(save, read...), logon, staleEdit[1])
		if len(conflict) != 20 || binary.LittleEndian.Uint32(conflict[10:]) != 0x80040802 ||
			binary.LittleEndian.Uint32(conflict[16:]) != 0x80040802 || !bytes.Equal(latest, changeKey()) {
			t.Fatalf("stale view save/read: %x", conflict)
		}
		release(firstEdit[1])
		release(staleEdit[1])
		release(c)
		release(f)
	}
	for _, label := range []string{"Tasks", "Notes", "Contacts", "Outbox"} {
		folder := open(mapiTestSyncFID(owner, "special", label))
		row, _ := call(mapiTestTags(7, 0, 0x670a0040, 0x670b0003, 0x36030003, 0x36020003), folder)
		success(row, 7)
		if len(row) != 27 || row[6] != 0 || binary.LittleEndian.Uint64(row[7:]) == 0 {
			t.Fatalf("%s status: %x", label, row)
		}
		release(folder)
	}
	for _, label := range []string{"Calendar", "Contacts", "Tasks", "Notes"} {
		folder := open(mapiTestSyncFID(owner, "special", label))
		req := append([]byte{0x3e, 0, 0, 1, 2}, mapiTestTags(0x12, 1, 0x66710014, 0x6672001f, 0x66730003)...)
		row, h := call(append(req, 0x15, 0, 1, 0, 1, 12, 0), folder, mapiTestUnused)
		if len(row) < 23 || row[20] < 2 || !bytes.Contains(row, mapiTestUTF16("Default")) {
			t.Fatalf("%s permissions %x", label, row)
		}
		success(row, 0x3e)
		success(row[6:], 0x12)
		success(row[13:], 0x15)
		release(h[1])
		release(folder)
	}
	checkView(inbox, 15, 80)
	rootHandle := open(root)
	hierarchy := collector(rootHandle, 0)
	createFolder := func(offset uint64, parent []byte, name string) {
		t.Helper()
		request := mapiTestHierarchyRequest(parent, key(offset), foreignCK(byte(offset+1)), nil, name)
		out, _ := call(request, hierarchy)
		success(out, 0x73)
		if len(out) != 14 || binary.LittleEndian.Uint64(out[6:]) != 0 {
			t.Fatalf("incorrect hierarchy response: %x", out)
		}
	}
	createFolder(0, nil, "Replica A")
	createFolder(1, key(0), "Replica child")
	createFolder(2, nil, "Replica B")
	createFolder(3, nil, "Replica empty")
	journalProperties := binary.LittleEndian.AppendUint32(nil, 0x3613001f)
	journalProperties = append(journalProperties, mapiTestUTF16("IPF.Journal")...)
	journalProperties = binary.LittleEndian.AppendUint32(journalProperties, 0x10f4000b)
	journalProperties = append(journalProperties, 1)
	journalProperties = binary.LittleEndian.AppendUint32(journalProperties, 0x3004001f)
	journalProperties = append(journalProperties, mapiTestUTF16("Journal metadata")...)
	journalProperties = binary.LittleEndian.AppendUint32(journalProperties, 0x30070040)
	journalProperties = binary.LittleEndian.AppendUint64(journalProperties, 134000000000000000)
	for _, tag := range []uint32{0x3fe4000b, 0x3fe5000b} {
		journalProperties = append(binary.LittleEndian.AppendUint32(journalProperties, tag), 0)
	}
	journalProperties = binary.LittleEndian.AppendUint32(journalProperties, 0x36de0003)
	journalProperties = binary.LittleEndian.AppendUint32(journalProperties, 1)
	journal := mapiTestHierarchyRequestWithProperties(nil, key(12), foreignCK(5), nil, "Journal", 7, journalProperties)
	journalReply, _ := call(journal, hierarchy)
	success(journalReply, 0x73)
	journalHandle := open(id(12))
	journalClass, _ := call(mapiTestTags(0x07, 0, 0x3613001f), journalHandle)
	success(journalClass, 0x07)
	if !bytes.Contains(journalClass, mapiTestUTF16("IPF.Journal")) {
		t.Fatalf("journal lost its container class: %x", journalClass)
	}
	journalFlags, _ := call(mapiTestTags(0x07, 0, 0x36de0003), journalHandle)
	success(journalFlags, 0x07)
	if len(journalFlags) != 11 || binary.LittleEndian.Uint32(journalFlags[7:]) != 1 {
		t.Fatalf("journal lost Outlook folder flags: %x", journalFlags)
	}
	release(journalHandle)
	replayed, _ := call(mapiTestHierarchyRequest(nil, key(0), foreignCK(1), nil, "Replica A"), hierarchy)
	if len(replayed) != 6 || binary.LittleEndian.Uint32(replayed[2:]) != 0x80040801 {
		t.Fatalf("folder creation retry: %x", replayed)
	}
	parentA := open(id(0))
	child := open(id(1))
	parentB := open(id(2))
	release(parentA)
	release(child)

	// A file underneath the subtree must still open after moving the parent.
	childBox, err := store.GetMailbox(ctx, owner.ID, "Replica A/Replica child")
	if err != nil {
		t.Fatal(err)
	}
	seed := []byte("Subject: Stored inside child\r\n\r\nPersistent body")
	path, size, err := disk.Deliver(owner.Email, childBox.Name, seed)
	if err != nil {
		t.Fatal(err)
	}
	inside, err := store.InsertMessage(ctx, &storage.Message{MailboxID: childBox.ID, FilePath: path, Size: size})
	if err != nil {
		t.Fatal(err)
	}
	treeData, folderState := getState(rootHandle, 2, nil)
	inboxSource := append(bytes.Clone(guid), binary.LittleEndian.AppendUint64(nil, inbox)[2:]...)
	inboxFolderProps := mapiTestFolderTransfer(t, treeData, inboxSource)
	inboxPCL := mapiTestSyncBinary(t, inboxFolderProps, 0x65e30102)
	inboxParent := mapiTestSyncBinary(t, inboxFolderProps, 0x65e10102)
	inboxProperties := binary.LittleEndian.AppendUint32(nil, 0x3613001f)
	inboxProperties = append(inboxProperties, mapiTestUTF16("IPF.Note")...)
	for _, tag := range []uint32{0x36d00102, 0x36d10102, 0x36d20102, 0x36d30102, 0x36d40102, 0x36d70102} {
		inboxProperties = mapiTestReplicaBinary(inboxProperties, tag, nil)
	}
	inboxProperties = binary.LittleEndian.AppendUint32(inboxProperties, 0x36d81102)
	inboxProperties = binary.LittleEndian.AppendUint32(inboxProperties, 2)
	inboxProperties = binary.LittleEndian.AppendUint16(inboxProperties, 0)
	inboxProperties = binary.LittleEndian.AppendUint16(inboxProperties, 0)
	inboxProperties = mapiTestReplicaBinary(inboxProperties, 0x36d90102, make([]byte, 4))
	inboxProperties = mapiTestReplicaBinary(inboxProperties, 0x36da0102, make([]byte, 4))
	inboxUpload := mapiTestHierarchyRequestWithProperties(inboxParent, inboxSource, foreignCK(19), inboxPCL, "Inbox", 10, inboxProperties)
	out, _ := call(append(inboxUpload, 0x7b, 0, 1), hierarchy, logon)
	success(out, 0x73)
	success(out[14:], 0x7b)
	inboxMetadataHandle := open(inbox)
	ids, _ := call(mapiTestTags(0x07, 0, 0x36d40102), inboxMetadataHandle)
	success(ids, 0x07)
	if len(ids) != 55 || binary.LittleEndian.Uint16(ids[7:]) != 46 {
		t.Fatalf("canonical Tasks EntryID missing after inbox hierarchy upload: %x", ids)
	}
	replayInbox, _ := call(mapiTestHierarchyRequestWithProperties(inboxParent, inboxSource, foreignCK(20), nil, "Inbox", 10, inboxProperties), hierarchy)
	if len(replayInbox) != 6 || binary.LittleEndian.Uint32(replayInbox[2:]) != 0x80040801 {
		t.Fatalf("unchanged folder conflicts %x", replayInbox)
	}
	changedProperties := bytes.Clone(inboxProperties)
	changedProperties[len(changedProperties)-1] ^= 1
	conflictInbox, _ := call(mapiTestHierarchyRequestWithProperties(inboxParent, inboxSource, foreignCK(21), nil, "Inbox", 10, changedProperties), hierarchy)
	if len(conflictInbox) != 6 || binary.LittleEndian.Uint32(conflictInbox[2:]) != 0x80040802 {
		t.Fatalf("stale folder modification accepted %x", conflictInbox)
	}
	release(inboxMetadataHandle)
	folderProps := mapiTestFolderTransfer(t, treeData, key(0))
	folderPCL := mapiTestSyncBinary(t, folderProps, 0x65e30102)
	rename := mapiTestHierarchyRequest(key(2), key(0), foreignCK(16), folderPCL, "Replica renamed")
	out, _ = call(rename, hierarchy)
	success(out, 0x73)
	movedChild, err := store.GetMailbox(ctx, owner.ID, "Replica B/Replica renamed/Replica child")
	if err != nil || movedChild.ID != childBox.ID {
		t.Fatalf("hierarchy move lost child identity: %v, %v", movedChild, err)
	}
	inside, err = store.GetMessageByID(ctx, inside.ID)
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := disk.Read(inside.FilePath); err != nil || !bytes.Equal(raw, seed) {
		t.Fatalf("hierarchy move broke stored mail: %q, %v", raw, err)
	}
	child = open(id(1))
	release(child)
	stale, _ := call(mapiTestHierarchyRequest(nil, key(0), foreignCK(17), folderPCL, "Stale overwrite"), hierarchy)
	if len(stale) != 6 || binary.LittleEndian.Uint32(stale[2:]) != 0x80040802 {
		t.Fatalf("stale hierarchy overwrite returned %x", stale)
	}
	mapiTestUploadCheckpoint(t, call, hierarchy, folderState)
	out, _ = call(mapiTestReplicaDelete(1, key(3)), hierarchy)
	success(out, 0x74)
	if _, err := store.GetMailbox(ctx, owner.ID, "Replica empty"); err != storage.ErrNotFound {
		t.Fatalf("empty folder deletion: %v", err)
	}
	_, folderState = getState(rootHandle, 2, folderState)
	mapiTestUploadCheckpoint(t, call, hierarchy, folderState)
	refused, _ := call(mapiTestReplicaDelete(1, key(1)), hierarchy)
	if len(refused) != 6 || binary.LittleEndian.Uint32(refused[2:]) != 0x8004060a {
		t.Fatalf("deleting folder with mail returned %x", refused)
	}

	inboxHandle := open(inbox)
	// Retiring a never-saved ID does not delete a native object and the ID
	// cannot subsequently be used to upload a draft.
	retired := binary.LittleEndian.AppendUint16([]byte{0x93, 0, 0}, 52)
	retired = binary.LittleEndian.AppendUint32(retired, 1)
	retired = append(append(retired, key(9)...), 0, 0)
	retired = append(append(retired, key(10)...), 0, 0)
	out, _ = call(retired, inboxHandle)
	success(out, 0x93)
	requested := append(append([]byte{0x44, 0, 0}, key(0)...), 0, 0)
	out, _ = call(requested, logon)
	success(out, 0x44)
	if len(out) != 14 || binary.LittleEndian.Uint64(out[6:]) != id(0) {
		t.Fatalf("local ID conversion returned %x", out)
	}

	props := mapiTestTags(0x07, 0, 0x36d70102, 0x36d00102, 0x36d10102, 0x36d30102)
	reply, _ = call(props, inboxHandle)
	success(reply, 7)
	if len(reply) != 7+4*48 || reply[6] != 0 {
		t.Fatalf("missing special folders: %x", reply)
	}
	calendarFID := mapiTestFolderFID(reply[7+48 : 7+2*48])
	checkView(calendarFID, 14, 81)

	// These are the three folder properties requested around a calendar sync.
	cal, err := store.GetCalendarByName(ctx, owner.ID, "default")
	if err != nil {
		t.Fatal(err)
	}
	calHandle := open(calendarFID)
	calendarStatus := func() (uint64, uint32) {
		t.Helper()
		row, _ := call(mapiTestTags(0x07, 0, 0x670a0040, 0x670b0003, 0x36030003), calHandle)
		success(row, 7)
		if len(row) != 23 || row[6] != 0 || binary.LittleEndian.Uint32(row[19:]) != 0 {
			t.Fatalf("calendar folder status: %x", row)
		}
		return binary.LittleEndian.Uint64(row[7:]), binary.LittleEndian.Uint32(row[15:])
	}
	stamp, deleted := calendarStatus()
	if stamp == 0 {
		t.Fatal("missing commit time")
	}
	event := &storage.CalendarObject{CalendarID: cal.ID, Component: "VEVENT", UID: "folder-status", HrefName: "folder-status.ics",
		Data: "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:folder-status\r\nDTSTART:20261223T090000Z\r\nDTEND:20261223T100000Z\r\nSUMMARY:Status\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"}
	if _, err := store.UpsertCalendarObject(ctx, event); err != nil {
		t.Fatal(err)
	}
	inserted, n := calendarStatus()
	if inserted <= stamp || n != deleted {
		t.Fatal("wrong creation hints")
	}
	if err := store.DeleteCalendarObject(ctx, cal.ID, event.HrefName); err != nil {
		t.Fatal(err)
	}
	removed, n := calendarStatus()
	if removed <= inserted || n != deleted+1 {
		t.Fatal("wrong deletion hints")
	}
	if stable, count := calendarStatus(); stable != removed || count != n {
		t.Fatal("folder status changed during read")
	}
	release(calHandle)
	inboxBox, err := store.GetMailbox(ctx, owner.ID, "INBOX")
	if err != nil {
		t.Fatal(err)
	}
	counts, err := store.(storage.MailboxCountsReader).CountMailboxMessages(ctx, []string{inboxBox.ID})
	if err != nil {
		t.Fatal(err)
	}
	inboxStatus := func(wantUnread int) (uint64, uint32) {
		t.Helper()
		row, _ := call(mapiTestTags(0x07, 0, 0x670a0040, 0x670b0003, 0x36030003), inboxHandle)
		success(row, 7)
		if len(row) != 23 || row[6] != 0 || int(binary.LittleEndian.Uint32(row[19:])) != wantUnread {
			t.Fatalf("inbox folder status: %x, want %d unread", row, wantUnread)
		}
		return binary.LittleEndian.Uint64(row[7:]), binary.LittleEndian.Uint32(row[15:])
	}
	unread := counts[inboxBox.ID].Unread
	beforeMail, oldCount := inboxStatus(unread)
	msg, err := store.InsertMessage(ctx, &storage.Message{MailboxID: inboxBox.ID, FilePath: "test-inbox-status"})
	if err != nil {
		t.Fatal(err)
	}
	afterMail, addedCount := inboxStatus(unread + 1)
	if beforeMail == 0 || afterMail <= beforeMail || addedCount != oldCount {
		t.Fatal("wrong inbox delivery hints")
	}
	if err = store.DeleteMessage(ctx, msg.ID); err != nil {
		t.Fatal(err)
	}
	afterDelete, newCount := inboxStatus(unread)
	if afterDelete <= afterMail || newCount != oldCount+1 {
		t.Fatal("wrong inbox deletion hints")
	}
	if stable, count := inboxStatus(unread); stable != afterDelete || count != newCount {
		t.Fatal("inbox status changed during read")
	}
	makeObject := func(i int, label string) (uint32, []byte) {
		t.Helper()
		fid := mapiTestFolderFID(reply[7+i*48 : 7+(i+1)*48])
		folder := open(fid)
		importer := collector(folder, 1)
		offset := uint64(4 + i)
		request := mapiTestReplicaChange(key(offset), foreignCK(byte(10+i)), nil)
		out, handles := call(request, importer, mapiTestUnused)
		success(out, 0x72)
		if len(handles) != 2 || handles[1] == mapiTestUnused {
			t.Fatalf("missing offline object handle: %v", handles)
		}
		// Outlook resolves a series of LIDs and string names on the new
		// message before sending any calendar properties to SaveChanges.
		if i == 1 {
			setGUID := []byte{2, 0x20, 6, 0, 0, 0, 0, 0, 0xc0, 0, 0, 0, 0, 0, 0, 0x46}
			lid := binary.LittleEndian.AppendUint32(append([]byte{0}, setGUID...), 0x8217)
			str := mapiTestUTF16("Проект")
			labelName := append(append(append([]byte{1}, setGUID...), byte(len(str))), str...)
			lookup := append(append([]byte{0x56, 0, 0, 0, 2, 0}, lid...), labelName...)
			miss, _ := call(lookup, handles[1])
			if len(miss) != 12 || binary.LittleEndian.Uint32(miss[8:]) != 0 {
				t.Fatalf("unregistered names: %x", miss)
			}
			lookup[3] = 2
			ids, _ := call(lookup, handles[1])
			if len(ids) != 12 || binary.LittleEndian.Uint16(ids[8:]) < 0x9000 || binary.LittleEndian.Uint16(ids[10:]) < 0x9000 || bytes.Equal(ids[8:10], ids[10:]) {
				t.Fatalf("property registration: %x", ids)
			}
			lookup[3] = 0
			again, _ := call(lookup, logon)
			if !bytes.Equal(again, ids) {
				t.Fatalf("property IDs changed across handles: %x", again)
			}
			reverse, _ := call(append([]byte{0x55, 0, 0, 2, 0}, ids[8:]...), handles[1])
			if len(reverse) < 8 || !bytes.Equal(reverse[8:], lookup[6:]) {
				t.Fatalf("reverse name lookup: %x", reverse)
			}
			// MS-OXCPRPT 3.2.5.6. Match sets by their wire GUID, retain the
			// order of ids and names, and ignore unassigned flag bits.
			queryNames := append([]byte{0x5f, 0, 0, 0x82, 1}, setGUID...)
			q, _ := call(append(queryNames, 0x5f, 0, 0, 3, 0), handles[1])
			wantQuery := append([]byte{0x5f, 0, 0, 0, 0, 0, 1, 0}, ids[10:]...)
			wantQuery = append(wantQuery, labelName...)
			wantQuery = append(wantQuery, 0x5f, 0, 0, 0, 0, 0, 0, 0)
			if !bytes.Equal(q, wantQuery) {
				t.Fatalf("filtered names %x", q)
			}
			q, _ = call(append([]byte{0x5f, 0, 0, 1, 1}, setGUID...), logon)
			if len(q) != 8+6*(2+21) || binary.LittleEndian.Uint16(q[6:]) != 6 || !bytes.Equal(q[18:20], ids[8:10]) || !bytes.HasSuffix(q, lid) {
				t.Fatalf("built-in and assigned LIDs %x", q)
			}
			storeNames := store.(interface {
				MAPINames(context.Context, string) (map[uint16][]byte, error)
			})
			saved, err := storeNames.MAPINames(ctx, owner.ID)
			if err != nil || !bytes.Equal(saved[binary.LittleEndian.Uint16(ids[8:])], lid) {
				t.Fatalf("missing persistent name: %v", err)
			}
		}
		set := mapiTestTaggedText(1, 0x0037001f, label)
		if i == 1 {
			tags := []byte{2, 0}
			for j, tag := range []uint32{0x820d0040, 0x820e0040} {
				ticks := uint64(time.Date(2026, 12, 9, 15+j, 0, 0, 0, time.UTC).Unix()+11644473600) * 10_000_000
				tags = binary.LittleEndian.AppendUint32(tags, tag)
				tags = binary.LittleEndian.AppendUint64(tags, ticks)
			}
			set = append(set, 0x0a, 0, 1)
			set = binary.LittleEndian.AppendUint16(set, uint16(len(tags)))
			set = append(set, tags...)
		}
		res, _ := call(set, importer, handles[1])
		success(res, 0x0a)
		res, _ = call([]byte{0x0c, 0, 0, 1, 2}, importer, handles[1])
		success(res, 0x0c)
		if len(res) != 15 || binary.LittleEndian.Uint64(res[7:]) != id(offset) {
			t.Fatalf("save did not retain the client MID: %x", res)
		}
		res, _ = call(request, importer, mapiTestUnused)
		if len(res) != 6 || binary.LittleEndian.Uint32(res[2:]) != 0x80040801 {
			t.Fatalf("creation replay returned %x", res)
		}
		release(handles[1])
		release(importer)
		snapshot, _ := getState(folder, 1, nil)
		if !bytes.Contains(snapshot, mapiTestUTF16(label)) || !bytes.Contains(snapshot, key(offset)) {
			t.Fatalf("new cached object missing from download: %x", snapshot)
		}
		return folder, snapshot
	}

	drafts, draftData := makeObject(0, "Offline cached draft")
	discardedDraftCollector := collector(drafts, 1)
	out, _ = call(mapiTestReplicaChange(key(9), foreignCK(31), nil), discardedDraftCollector, mapiTestUnused)
	if len(out) != 6 || binary.LittleEndian.Uint32(out[2:]) != 0x80040800 {
		t.Fatalf("retired ID was reusable: %x", out)
	}
	release(discardedDraftCollector)
	draftData = mapiTestFolderTransfer(t, draftData, key(4))
	for i, name := range []string{"Offline cached calendar item", "Offline cached contact", "Offline cached note"} {
		folder, _ := makeObject(i+1, name)
		release(folder)
	}

	// Move the uploaded draft by its persisted GID. A move replaces the MID
	// but keeps the same stored message and body.
	mover := collector(parentB, 1)
	sourceFID := mapiTestFolderFID(reply[7:55])
	sourceGID := append(bytes.Clone(guid), binary.LittleEndian.AppendUint64(nil, sourceFID)[2:]...)
	move := []byte{0x78, 0, 0}
	for _, item := range [][]byte{sourceGID, key(4), mapiTestSyncBinary(t, draftData, 0x65e30102), key(8), foreignCK(19)} {
		move = binary.LittleEndian.AppendUint32(move, uint32(len(item)))
		move = append(move, item...)
	}
	out, _ = call(move, mover)
	success(out, 0x78)
	out, _ = call(move, mover)
	if len(out) != 6 || binary.LittleEndian.Uint32(out[2:]) != 0x80040801 {
		t.Fatalf("move duplicate returned %x", out)
	}
	dest, _ := getState(parentB, 1, nil)
	if !bytes.Contains(dest, key(8)) || !bytes.Contains(dest, mapiTestUTF16("Offline cached draft")) ||
		bytes.Contains(dest, key(4)) {
		t.Fatalf("moved object missing from destination: %x", dest)
	}
	remaining, _ := getState(drafts, 1, nil)
	if bytes.Contains(remaining, mapiTestUTF16("Offline cached draft")) {
		t.Fatal("moved draft still visible in the source")
	}
	trashFID := mapiTestSyncFID(owner, "special", "Deleted Items")
	trash := open(trashFID)
	trashCollector := collector(trash, 1)
	sr := append(bytes.Clone(guid), binary.LittleEndian.AppendUint64(nil, id(2))[2:]...)
	moveToTrash := []byte{0x78, 0, 0}
	for _, item := range [][]byte{sr, key(8), mapiTestSyncBinary(t, dest, 0x65e30102), key(11), foreignCK(25)} {
		moveToTrash = binary.LittleEndian.AppendUint32(moveToTrash, uint32(len(item)))
		moveToTrash = append(moveToTrash, item...)
	}
	out, _ = call(moveToTrash, trashCollector)
	success(out, 0x78)
	release(trashCollector)
	release(trash)
	// Refreshing the folder list after physical Trash creation must not
	// change the already published ID.
	trash = open(trashFID)
	recycled, _ := getState(trash, 1, nil)
	if !bytes.Contains(recycled, key(11)) || !bytes.Contains(recycled, mapiTestUTF16("Offline cached draft")) {
		t.Fatalf("moved draft absent from Deleted Items: %x", recycled)
	}
	boxes, err := store.ListMailboxes(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	var trashID string
	for _, box := range boxes {
		if storage.SystemMailboxRole(box.Name) == "trash" {
			trashID = box.ID
		}
	}
	if trashID == "" {
		t.Fatal("missing materialized Deleted Items")
	}
	reserved, _ := call(binary.LittleEndian.AppendUint32([]byte{0x7f, 0, 0}, 1), logon)
	success(reserved, 0x7f)
	if len(reserved) != 28 {
		t.Fatalf("bad allocation %x", reserved)
	}
	var allocated [8]byte
	allocated[0] = 1
	copy(allocated[2:], reserved[22:])
	verifyOfflineAppend(t, call, collector, trash, trashID, store, reserved[6:], foreignCK(97), binary.LittleEndian.Uint64(allocated[:]), false)
	// Outlook opens a different collector before emptying Deleted Items.
	// An unrelated item not covered by this collector's state still prevents
	// the entire batch from committing, even after an acknowledged append.
	reopenedTrash := open(trashFID)
	deleteCollector := collector(reopenedTrash, 1)
	mixed, _ := call(mapiTestReplicaDelete(2, reserved[6:], key(11)), deleteCollector)
	if len(mixed) != 6 || binary.LittleEndian.Uint32(mixed[2:]) != 0x80040802 {
		t.Fatalf("unseen delete accepted %x", mixed)
	}
	trashRows, err := store.ListMessages(ctx, trashID)
	if err != nil || !slices.ContainsFunc(trashRows, func(m *storage.Message) bool { return m.Subject == "Offline personal item" }) {
		t.Fatalf("partial deletion of mixed batch %v", err)
	}
	// A receipt is not a wildcard for future revisions of the same MID.
	for _, msg := range trashRows {
		if msg.Subject != "Offline personal item" {
			continue
		}
		if err := store.UpdateMessageFlags(ctx, msg.ID, msg.Flags+" \\Flagged"); err != nil {
			t.Fatal(err)
		}
		staleDelete, _ := call(mapiTestReplicaDelete(2, reserved[6:]), deleteCollector)
		if len(staleDelete) != 6 || binary.LittleEndian.Uint32(staleDelete[2:]) != 0x80040802 {
			t.Fatalf("changed upload was deleted %x", staleDelete)
		}
		if err := store.UpdateMessageFlags(ctx, msg.ID, msg.Flags); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		removed, _ := call(mapiTestReplicaDelete(2, reserved[6:]), deleteCollector)
		success(removed, 0x74)
	}
	trashRows, err = store.ListMessages(ctx, trashID)
	if err != nil || slices.ContainsFunc(trashRows, func(m *storage.Message) bool { return m.Subject == "Offline personal item" }) {
		t.Fatalf("acknowledged append not deleted %v", err)
	}
	release(deleteCollector)
	release(reopenedTrash)
	reserved, _ = call(binary.LittleEndian.AppendUint32([]byte{0x7f, 0, 0}, 1), logon)
	success(reserved, 0x7f)
	if len(reserved) != 28 {
		t.Fatalf("bad inbox allocation %x", reserved)
	}
	copy(allocated[2:], reserved[22:])
	verifyOfflineAppend(t, call, collector, open(inbox), inboxBox.ID, store, reserved[6:], foreignCK(99), binary.LittleEndian.Uint64(allocated[:]), true)
	// An unsaved Outbox message has no backing object. Return the ICS
	// missing-source status so the client can append its local copy.
	sentHandle := open(mapiTestSyncFID(owner, "special", "Sent Items"))
	sentUpload := collector(sentHandle, 1)
	outboxFID := mapiTestSyncFID(owner, "special", "Outbox")
	outboxSource := append(bytes.Clone(guid), binary.LittleEndian.AppendUint64(nil, outboxFID)[2:]...)
	missing := []byte{0x78, 0, 0}
	for _, v := range [][]byte{outboxSource, key(15), nil, key(14), foreignCK(101)} {
		missing = append(binary.LittleEndian.AppendUint32(missing, uint32(len(v))), v...)
	}
	moveResult, _ := call(missing, sentUpload)
	if len(moveResult) != 6 || binary.LittleEndian.Uint32(moveResult[2:]) != 0x80040800 {
		t.Fatalf("missing outbound item %x", moveResult)
	}
	release(sentUpload)
	release(sentHandle)
	release(trash)
	release(mover)
	release(drafts)
	verifyOfflineAppend(t, call, collector, open(id(1)), childBox.ID, store, key(13), foreignCK(92), id(13), false)
	// Outlook creates a local synchronization log and reads its CK in one batch.
	personal := open(id(1))
	direct := append(binary.LittleEndian.AppendUint64([]byte{6, 0, 0, 1, 0xff, 0x0f}, id(1)), 0)
	direct = append(direct, mapiTestTaggedText(1, 0x0037001f, "Personal sync record")...)
	direct = append(direct, mapiTestTaggedText(1, 0x1000001f, "Fixture")...)
	direct = append(direct, 0x0c, 0, 0, 1, 2)
	direct = append(direct, mapiTestTags(7, 1, 0x65e20102)...)
	saved, sh := call(direct, personal, mapiTestUnused)
	if len(saved) != 69 || saved[44] != 0 || binary.LittleEndian.Uint16(saved[45:]) != 22 {
		t.Fatalf("save and read CK %x", saved)
	}
	success(saved, 6)
	success(saved[23:], 0x0c)
	success(saved[38:], 7)
	again, _ := call(mapiTestTags(7, 1, 0x65e20102), sh...)
	if !bytes.Equal(again, saved[38:]) {
		t.Fatalf("private CK on saved handle %x", again)
	}
	denied, _ := call([]byte{0x4a, 0, 1}, sh...)
	if len(denied) != 6 || binary.LittleEndian.Uint32(denied[2:]) != 0x80070005 {
		t.Fatalf("private record submitted %x", denied)
	}
	release(sh[1])
	reopen := binary.LittleEndian.AppendUint64([]byte{3, 0, 0, 1, 0xff, 0x0f}, id(1))
	opened, oh := call(binary.LittleEndian.AppendUint64(append(reopen, 0), binary.LittleEndian.Uint64(saved[30:])), logon, mapiTestUnused)
	success(opened, 3)
	readKey, _ := call(mapiTestTags(7, 1, 0x65e20102), oh...)
	if !bytes.Equal(readKey, saved[38:]) {
		t.Fatalf("private CK changed %x", readKey)
	}
	release(oh[1])
	release(personal)

	// A non-FAI Outlook view in the non-IPM subtree is not a mail
	// delivery. It must remain distinct from the hidden contents table.
	viewsFID := mapiTestSyncFID(owner, "special", "Common Views")
	views := open(viewsFID)
	config := append(binary.LittleEndian.AppendUint64([]byte{6, 0, 0, 1, 0xff, 0x0f}, viewsFID), 0)
	config = append(config, mapiTestTaggedText(1, 0x001a001f, "IPM.Microsoft.FolderDesign.NamedView")...)
	config = append(config, mapiTestTaggedText(1, 0x0037001f, "View fixture")...)
	config = append(config, 0x0c, 0, 0, 1, 2)
	config = append(config, mapiTestTags(7, 1, 0x65e20102)...)
	createdView, vh := call(config, logon, mapiTestUnused)
	success(createdView, 6)
	if len(createdView) != 69 || createdView[44] != 0 || binary.LittleEndian.Uint16(createdView[45:]) != 22 {
		t.Fatalf("private view save %x", createdView)
	}
	success(createdView[23:], 0x0c)
	success(createdView[38:], 7)
	viewMID := binary.LittleEndian.Uint64(createdView[30:])
	noMail, _ := call([]byte{0x4a, 0, 1}, vh...)
	if len(noMail) < 6 || binary.LittleEndian.Uint32(noMail[2:]) == 0 {
		t.Fatalf("attempted to mail a view %x", noMail)
	}
	release(vh[1])
	viewOpen := binary.LittleEndian.AppendUint64([]byte{3, 0, 0, 1, 0xff, 0x0f}, viewsFID)
	readView, openedView := call(binary.LittleEndian.AppendUint64(append(viewOpen, 0), viewMID), logon, mapiTestUnused)
	success(readView, 3)
	propsView, _ := call(mapiTestTags(7, 1, 0x67aa000b, 0x0037001f, 0x65e20102), openedView...)
	if len(propsView) < 8 || propsView[6] != 0 || propsView[7] != 0 || !bytes.Contains(propsView, mapiTestUTF16("View fixture")) || !bytes.HasSuffix(propsView, createdView[45:]) {
		t.Fatalf("private view readback %x", propsView)
	}
	release(openedView[1])
	for _, flag := range []byte{0, 2} {
		table, tabHandles := call([]byte{5, 0, 0, 1, flag}, views, mapiTestUnused)
		success(table, 5)
		if len(table) != 10 || binary.LittleEndian.Uint32(table[6:]) != uint32(1-flag/2) {
			t.Fatalf("private table %d: %x", flag, table)
		}
		release(tabHandles[1])
	}
	viewData, viewState := getState(views, 1, nil)
	if !bytes.Contains(viewData, mapiTestUTF16("View fixture")) {
		t.Fatalf("missing private item in normal sync %x", viewData)
	}
	if unchanged, _ := getState(views, 1, viewState); bytes.Contains(unchanged, mapiTestUTF16("View fixture")) {
		t.Fatal("repeated private change")
	}
	viewDelete := collector(views, 1)
	viewSource := mapiTestSyncBinary(t, viewData, 0x65e00102)
	viewRemove := mapiTestReplicaDelete(2, viewSource)
	if reply, _ := call(viewRemove, viewDelete); len(reply) != 6 || binary.LittleEndian.Uint32(reply[2:]) != 0x80040802 {
		t.Fatalf("unseen view delete %x", reply)
	}
	mapiTestUploadCheckpoint(t, call, viewDelete, viewState)
	for range 2 {
		reply, _ := call(viewRemove, viewDelete)
		success(reply, 0x74)
	}
	release(viewDelete)
	afterRemoval, _ := getState(views, 1, nil)
	if bytes.Contains(afterRemoval, mapiTestUTF16("View fixture")) {
		t.Fatal("deleted view reappeared")
	}
	release(views)
	searchFID := mapiTestSyncFID(owner, "special", "Search")
	searchAttempt, _ := call(append(binary.LittleEndian.AppendUint64([]byte{6, 0, 0, 1, 0xff, 0x0f}, searchFID), 0), logon, mapiTestUnused)
	if len(searchAttempt) != 6 || binary.LittleEndian.Uint32(searchAttempt[2:]) != 0x80070005 {
		t.Fatalf("search folder accepted a message %x", searchAttempt)
	}
	verifyMAPIViews(t, call, logon, inboxHandle, inbox, mapiTestSyncFID(owner, "special", "Outbox"), root)
	release(parentB)
	release(inboxHandle)
	release(hierarchy)
	release(rootHandle)
}

func mapiTestUploadCheckpoint(t *testing.T, call func([]byte, ...uint32) ([]byte, []uint32), handle uint32, state map[uint32][]byte) {
	t.Helper()
	for tag, value := range state {
		begin := binary.LittleEndian.AppendUint32([]byte{0x75, 0, 0}, tag)
		begin = binary.LittleEndian.AppendUint32(begin, uint32(len(value)))
		out, _ := call(begin, handle)
		if len(out) != 6 || binary.LittleEndian.Uint32(out[2:]) != 0 {
			t.Fatalf("bad state upload: %x", out)
		}
		chunk := binary.LittleEndian.AppendUint32([]byte{0x76, 0, 0}, uint32(len(value)))
		out, _ = call(append(chunk, value...), handle)
		if len(out) != 6 || binary.LittleEndian.Uint32(out[2:]) != 0 {
			t.Fatalf("bad state chunk: %x", out)
		}
		out, _ = call([]byte{0x77, 0, 0}, handle)
		if len(out) != 6 || binary.LittleEndian.Uint32(out[2:]) != 0 {
			t.Fatalf("bad state terminator: %x", out)
		}
	}
}

func mapiTestReplicaBinary(out []byte, tag uint32, value []byte) []byte {
	out = binary.LittleEndian.AppendUint32(out, tag)
	out = binary.LittleEndian.AppendUint16(out, uint16(len(value)))
	return append(out, value...)
}

func mapiTestHierarchyRequest(parent, source, change, lineage []byte, name string) []byte {
	properties := binary.LittleEndian.AppendUint32(nil, 0x3613001f)
	properties = append(properties, mapiTestUTF16("IPF.Note")...)
	return mapiTestHierarchyRequestWithProperties(parent, source, change, lineage, name, 1, properties)
}

func mapiTestHierarchyRequestWithProperties(parent, source, change, lineage []byte, name string, count uint16, properties []byte) []byte {
	out := mapiTestReplicaBinary([]byte{0x73, 0, 0, 6, 0}, 0x65e10102, parent)
	out = mapiTestReplicaBinary(out, 0x65e00102, source)
	out = binary.LittleEndian.AppendUint32(out, 0x30080040)
	out = binary.LittleEndian.AppendUint64(out, 134000000000000000)
	out = mapiTestReplicaBinary(out, 0x65e20102, change)
	out = mapiTestReplicaBinary(out, 0x65e30102, lineage)
	out = binary.LittleEndian.AppendUint32(out, 0x3001001f)
	out = append(out, mapiTestUTF16(name)...)
	out = binary.LittleEndian.AppendUint16(out, count)
	return append(out, properties...)
}

func mapiTestReplicaChange(source, change, lineage []byte) []byte {
	out := mapiTestReplicaBinary([]byte{0x72, 0, 0, 1, 0x40, 4, 0}, 0x65e00102, source)
	out = binary.LittleEndian.AppendUint32(out, 0x30080040)
	out = binary.LittleEndian.AppendUint64(out, 134000000000000000)
	out = mapiTestReplicaBinary(out, 0x65e20102, change)
	return mapiTestReplicaBinary(out, 0x65e30102, lineage)
}

func mapiTestReplicaDelete(flags byte, keys ...[]byte) []byte {
	out := binary.LittleEndian.AppendUint32([]byte{0x74, 0, 0, flags, 1, 0}, 0x00001102)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(keys)))
	for _, key := range keys {
		out = binary.LittleEndian.AppendUint16(out, uint16(len(key)))
		out = append(out, key...)
	}
	return out
}

func mapiTestFolderTransfer(t *testing.T, data, key []byte) []byte {
	t.Helper()
	marker := []byte{3, 0, 0x12, 0x40}
	for _, part := range strings.Split(string(data), string(marker)) {
		source := binary.LittleEndian.AppendUint32(nil, 0x65e00102)
		source = binary.LittleEndian.AppendUint32(source, uint32(len(key)))
		if bytes.Contains([]byte(part), append(source, key...)) {
			return []byte(part)
		}
	}
	t.Fatalf("folder %x not present in hierarchy transfer", key)
	return nil
}

// verifyViewCopy consumes the source handle during the chunked read.
func verifyViewCopy(t *testing.T, call func([]byte, ...uint32) ([]byte, []uint32), source, folder uint32, ck []byte) {
	t.Helper()
	release := func(handle uint32) { call([]byte{1, 0, 0}, handle) }
	success := func(response []byte, op byte) {
		t.Helper()
		if len(response) < 6 || response[0] != op || binary.LittleEndian.Uint32(response[2:]) != 0 {
			t.Fatalf("view transfer ROP %02x failed: %x", op, response)
		}
	}
	// CopyTo and the first GetBuffer can arrive in the same Execute.
	// This is a messageContent stream, without an ICS change envelope.
	copyTo := []byte{0x4d, 0, 0, 1, 0, 0, 0, 0, 0, 1, 0, 0}
	buffer := []byte{0x4e, 0, 1, 0xbe, 0xba, 0xff, 0x7f}
	getView := func(req []byte) []byte {
		t.Helper()
		res, hs := call(append(bytes.Clone(req), buffer...), source, mapiTestUnused)
		success(res, 0x4d)
		success(res[6:], 0x4e)
		if len(res) < 21 || hs[1] == mapiTestUnused || res[1] != 1 || res[7] != 1 ||
			binary.LittleEndian.Uint16(res[12:]) != 3 || int(binary.LittleEndian.Uint16(res[19:])) != len(res)-21 {
			t.Fatalf("view transfer response: %x", res)
		}
		release(hs[1])
		return res[21:]
	}
	outlook := bytes.Clone(copyTo)
	outlook[6], outlook[9] = 0x20, 9
	fx := getView(outlook)
	pcl := mapiTestSyncBinary(t, fx, 0x65e30102)
	mt := bytes.Index(fx, []byte{0x40, 0, 8, 0x30})
	if !bytes.Contains(pcl, ck) || mt < 0 || mt+12 > len(fx) {
		t.Fatal("missing view metadata")
	}
	req := mapiTestTags(7, 0, 0x65e20102, 0x65e30102, 0x30080040, 0x0e0b0102, 0x001a001f)
	req[5] = 0
	got, _ := call(req, source)
	success(got, 7)
	want := append([]byte{1, 0, byte(len(ck)), 0}, ck...)
	want = append(binary.LittleEndian.AppendUint16(append(want, 0), uint16(len(pcl))), pcl...)
	want = append(append(want, 0), fx[mt+4:mt+12]...)
	// Missing client data must remain a per-property error.
	want = append(want, 0x0a, 0x0f, 0x01, 0x04, 0x80, 0)
	want = append(want, mapiTestUTF16("IPM.Microsoft.FolderDesign.NamedView")...)
	if !bytes.Equal(got[6:], want) {
		t.Fatalf("view read differs from FastTransfer: %x / %x", got[6:], want)
	}
	viewData := getView(copyTo)
	subject := mapiTestUTF16("private-folder-view")
	subjectProp := binary.LittleEndian.AppendUint32([]byte{0x1f, 0, 0x37, 0}, uint32(len(subject)))
	keyProp := append([]byte{2, 1, 0xe2, 0x65, byte(len(ck)), 0, 0, 0}, ck...)
	children := []byte{3, 0, 0x16, 0x40, 0xd, 0, 0x12, 0xe, 3, 0, 0x16, 0x40, 0xd, 0, 0x13, 0xe}
	if !bytes.Contains(viewData, append(subjectProp, subject...)) || !bytes.Contains(viewData, keyProp) || !bytes.HasSuffix(viewData, children) {
		t.Fatalf("view transfer missing saved properties: %x", viewData)
	}
	filtered := bytes.Clone(copyTo)
	filtered[4], filtered[10] = 1, 1
	filtered = binary.LittleEndian.AppendUint32(filtered, 0x0037001e)
	excluded := getView(filtered)
	if bytes.Contains(excluded, subject) || !bytes.Contains(excluded, keyProp) || bytes.Contains(excluded, children) {
		t.Fatalf("view exclusion list or level ignored: %x", excluded)
	}
	// Read just one byte first. It cannot split a property tag.
	tiny := append(bytes.Clone(copyTo), 0x4e, 0, 1, 1, 0)
	initial, pending := call(tiny, source, mapiTestUnused)
	success(initial, 0x4d)
	success(initial[6:], 0x4e)
	if len(initial) != 21 || binary.LittleEndian.Uint16(initial[12:]) != 2 {
		t.Fatalf("short first buffer: %x", initial)
	}
	release(source)
	var joined []byte
	for i := 0; i <= len(viewData); i++ {
		part, _ := call([]byte{0x4e, 0, 0, 11, 0}, pending[1])
		success(part, 0x4e)
		if len(part) < 15 || len(part) > 26 || int(binary.LittleEndian.Uint16(part[13:])) != len(part)-15 {
			t.Fatalf("bad copy buffer: %x", part)
		}
		joined = append(joined, part[15:]...)
		if binary.LittleEndian.Uint16(part[6:]) == 3 {
			break
		}
		if len(part) == 15 || binary.LittleEndian.Uint16(part[6:]) != 1 {
			t.Fatalf("copy stream stalled: %x", part)
		}
	}
	if !bytes.Equal(viewData, joined) {
		t.Fatalf("chunked view differs: %x", joined)
	}
	done, _ := call([]byte{0x4e, 0, 0, 11, 0}, pending[1])
	success(done, 0x4e)
	if len(done) != 15 || binary.LittleEndian.Uint16(done[6:]) != 3 {
		t.Fatalf("completed stream was not exhausted: %x", done)
	}
	release(pending[1])
	// Reject unsupported sources at ROP level, preserving the batch.
	rejected, _ := call(append(bytes.Clone(copyTo), buffer...), folder, mapiTestUnused)
	if len(rejected) < 12 || binary.LittleEndian.Uint32(rejected[2:]) != 0x80040102 ||
		rejected[6] != 0x4e || binary.LittleEndian.Uint32(rejected[8:]) != 0x4b9 {
		t.Fatalf("invalid source should not abort Execute: %x", rejected)
	}
}

func verifyOfflineAppend(t *testing.T, call func([]byte, ...uint32) ([]byte, []uint32), collector func(uint32, byte) uint32, folder uint32, box string, store storage.Driver, source, change []byte, mid uint64, report bool) {
	t.Helper()
	upload := collector(folder, 1)
	request := mapiTestReplicaChange(source, change, nil)
	request[4] = 0
	check := func(row []byte, code uint32) {
		t.Helper()
		if len(row) < 6 || binary.LittleEndian.Uint32(row[2:]) != code {
			t.Fatalf("offline append status want %08x, got %x", code, row)
		}
	}
	row, h := call(request, upload, mapiTestUnused)
	check(row, 0)
	class := "IPM.Note"
	if report {
		class = "REPORT.IPM.Note.NDR"
		fields := append(mapiTestTaggedText(1, 0x001a001f, class), mapiTestTaggedText(1, 0x0065001f, "postmaster@elsewhere.test")...)
		row, _ = call(fields, upload, h[1])
		if !bytes.Equal(row, []byte{0x0a, 1, 0, 0, 0, 0, 0, 0, 0x0a, 1, 0, 0, 0, 0, 0, 0}) {
			t.Fatalf("report properties %x", row)
		}
	}
	row, _ = call(mapiTestTaggedText(1, 0x0037001f, "Offline personal item"), upload, h[1])
	check(row, 0)
	row, _ = call([]byte{0x32, 0, 1, 0}, upload, h[1])
	check(row, 0x80070005)
	save := []byte{0x0c, 0, 0, 1, 2}
	// Outlook saves and requests PidTagChangeKey in the same Execute.
	keyRequest := mapiTestTags(7, 1, 0x65e20102)
	row, _ = call(append(bytes.Clone(save), keyRequest...), upload, h[1])
	check(row, 0)
	if len(row) < 15 || binary.LittleEndian.Uint64(row[7:]) != mid {
		t.Fatalf("wrong append MID %x", row)
	}
	if len(row) != 46 || row[15] != 7 || row[21] != 0 || binary.LittleEndian.Uint16(row[22:]) != 22 ||
		!bytes.Equal(row[24:40], source[:16]) || bytes.Equal(row[40:], make([]byte, 6)) {
		t.Fatalf("no change key after offline append %x", row)
	}
	after, _ := call(keyRequest, upload, h[1])
	if !bytes.Equal(row[15:], after) {
		t.Fatalf("change key differs on saved handle %x vs %x", row[15:], after)
	}
	row, _ = call(mapiTestTags(7, 1, 0x0e070003, 0x001a001f), upload, h[1])
	if len(row) < 11 || row[6] != 0 || row[7]&8 != 0 || !bytes.Equal(row[11:], mapiTestUTF16(class)) {
		t.Fatalf("imported report readback %x", row)
	}
	row, _ = call(save, upload, h[1])
	check(row, 0x80070005)
	row, _ = call(request, upload, mapiTestUnused)
	check(row, 0x80040801)
	other := bytes.Clone(change)
	other[len(other)-1]++
	row, _ = call(mapiTestReplicaChange(source, other, nil), upload, mapiTestUnused)
	check(row, 0x80070005)
	items, err := store.ListMessages(t.Context(), box)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, m := range items {
		if m.Subject == "Offline personal item" {
			if storage.HasFlag(m.Flags, "$TaygaNDR") != report {
				t.Fatal("incorrect class for stored item")
			}
			count++
			if storage.HasFlag(m.Flags, "\\Draft") {
				t.Fatal("offline append stored as a draft")
			}
		}
	}
	if count != 1 {
		t.Fatalf("expected one offline item in nested mailbox, got %d", count)
	}
	for _, id := range []uint32{h[1], upload, folder} {
		call([]byte{1, 0, 0}, id)
	}
}

func verifyMAPIViews(t *testing.T, call func([]byte, ...uint32) ([]byte, []uint32), logon, folder uint32, inbox, outbox, other uint64) {
	t.Helper()
	code := func(out []byte, want uint32) {
		t.Helper()
		if len(out) < 6 || binary.LittleEndian.Uint32(out[2:]) != want {
			t.Fatalf("want result %08x, got %x", want, out)
		}
	}
	release := func(h uint32) { call([]byte{1, 0, 0}, h) }
	limit, _ := call(mapiTestTags(7, 0, 0x666d0003), logon)
	if len(limit) != 11 || limit[6] != 0 || binary.LittleEndian.Uint32(limit[7:]) != 32*1024 {
		t.Fatalf("submission limit %x", limit)
	}
	rights, _ := call(mapiTestTags(7, 0, 0x0ff40003), folder)
	if len(rights) != 11 || rights[6] != 0 || binary.LittleEndian.Uint32(rights[7:])&0x30 != 0x30 {
		t.Fatalf("inbox create rights %x", rights)
	}
	// A folder property read and permissions open share a single Execute.
	perms := append(mapiTestTags(7, 0, 0x0ff40003), 0x3e, 0, 0, 1, 2)
	perms = append(perms, mapiTestTags(0x12, 1, 0x66710014, 0x6672001f, 0x66730003, 0x0fff0102)...)
	acl, ah := call(append(perms, 0x15, 0, 1, 0, 1, 8, 0), folder, mapiTestUnused)
	if len(acl) < 33 || !bytes.Equal(acl[:11], rights) || acl[11] != 0x3e || acl[17] != 0x12 || acl[24] != 0x15 || acl[31] < 2 ||
		!bytes.Contains(acl, mapiTestUTF16("Default")) || !bytes.Contains(acl, mapiTestUTF16("Anonymous")) {
		t.Fatalf("folder ACL %x", acl)
	}
	release(ah[1])
	transport, _ := call([]byte{0x6d, 0, 0}, logon)
	code(transport, 0)
	if len(transport) != 14 || binary.LittleEndian.Uint64(transport[6:]) != outbox {
		t.Fatalf("transport folder: %x", transport)
	}
	invalid, _ := call([]byte{0x6d, 0, 0}, folder)
	code(invalid, 0x4b9)
	const class = "IPM.Configuration.TestView"
	find := func(flags byte, want uint64) {
		t.Helper()
		req := append([]byte{0x05, 0, 0, 1, flags}, mapiTestTags(0x12, 1, 0x67480014, 0x674a0014, 0x001a001f)...)
		req = append(req, 0x13, 0, 1, 0, 1, 0, 0, 0, 0, 0, 0x40, 0, 8, 0x30, 1)
		filter := append([]byte{4, 4, 0x1f, 0, 0x1a, 0, 0x1f, 0, 0x1a, 0}, mapiTestUTF16(class)...)
		req = binary.LittleEndian.AppendUint16(append(req, 0x4f, 0, 1, 0), uint16(len(filter)))
		req = append(append(req, filter...), 0, 0, 0)
		out, h := call(req, folder, mapiTestUnused)
		code(out, 0)
		defer release(h[1])
		if len(out) < 30 || out[24] != 0x4f {
			t.Fatalf("contents/search: %x", out)
		}
		if want == 0 {
			code(out[24:], 0x8004010f)
			return
		}
		code(out[24:], 0)
		expected := binary.LittleEndian.AppendUint64([]byte{0}, inbox)
		expected = binary.LittleEndian.AppendUint64(expected, want)
		expected = append(expected, mapiTestUTF16(class)...)
		if len(out) < 33 || out[31] != 1 || !bytes.Equal(out[32:], expected) {
			t.Fatalf("associated find row: %x", out)
		}
		read, _ := call([]byte{0x15, 0, 0, 0, 1, 1, 0}, h[1])
		if len(read) < 9 || !bytes.Equal(read[9:], expected) {
			t.Fatalf("associated query cursor: %x", read)
		}
	}
	count := func() uint32 {
		t.Helper()
		row, _ := call(mapiTestTags(7, 0, 0x36170003), folder)
		code(row, 0)
		if len(row) != 11 || row[6] != 0 {
			t.Fatalf("private count: %x", row)
		}
		return binary.LittleEndian.Uint32(row[7:])
	}
	before := count()
	find(2, 0)
	create := binary.LittleEndian.AppendUint64([]byte{6, 0, 0, 1, 0xff, 0x0f}, inbox)
	denied, _ := call(append(bytes.Clone(create), 0), folder, mapiTestUnused)
	code(denied, 0x80070005)
	denied, _ = call(append(binary.LittleEndian.AppendUint64(bytes.Clone(create[:6]), other), 1), folder, mapiTestUnused)
	code(denied, 0x80070005)
	// Release table, create a private item and resolve a named property.
	req := append([]byte{1, 0, 2}, append(create, 1)...)
	req = append(req, 0x56, 0, 1, 0, 1, 0, 0, 2, 0x20, 6, 0, 0, 0, 0, 0, 0xc0, 0, 0, 0, 0, 0, 0, 0x46, 0x0d, 0x82, 0, 0)
	table, th := call([]byte{5, 0, 0, 1, 2}, folder, mapiTestUnused)
	code(table, 0)
	out, h := call(req, folder, mapiTestUnused, th[1])
	code(out, 0)
	if len(out) != 17 || out[6] != 0 || !bytes.Equal(out[7:], []byte{0x56, 1, 0, 0, 0, 0, 1, 0, 0x0d, 0x82}) {
		t.Fatalf("new private item + name lookup: %x", out)
	}
	save := append(mapiTestTaggedText(1, 0x001a001f, class), 0x0c, 0, 0, 1, 2)
	read := mapiTestTags(7, 1, 0x674a0014, 0x65e00102, 0x65e20102, 0x65e30102, 0x30080040)
	out, _ = call(append(save, read...), folder, h[1])
	if len(out) < 38 {
		t.Fatalf("save private item: %x", out)
	}
	code(out[8:], 0)
	mid := binary.LittleEndian.Uint64(out[15:])
	if mid == 0 || out[29] != 0 || binary.LittleEndian.Uint64(out[30:]) != mid {
		t.Fatalf("private MID: %x", out)
	}
	release(h[1])
	find(2, mid)
	find(0, 0)
	find(0x22, 0)
	open := binary.LittleEndian.AppendUint64([]byte{3, 0, 0, 1, 0xff, 0x0f}, inbox)
	opened, oh := call(binary.LittleEndian.AppendUint64(append(open, 0), mid), logon, mapiTestUnused)
	code(opened, 0)
	again, _ := call(read, logon, oh[1])
	if !bytes.Equal(again, out[23:]) {
		t.Fatalf("reopened identity differs: %x versus %x", again, out[23:])
	}
	release(oh[1])
	if count() != before+1 {
		t.Fatal("private item count")
	}
	edit, eh := call(binary.LittleEndian.AppendUint64(append(open, 1), mid), logon, mapiTestUnused)
	code(edit, 0)
	update := append(mapiTestTaggedText(1, 0x0037001f, "new view"), 0x0c, 0, 0, 1, 2)
	got, _ := call(update, logon, eh[1])
	if len(got) != 23 || binary.LittleEndian.Uint64(got[15:]) != mid {
		t.Fatalf("edit private item: %x", got)
	}
	code(got[8:], 0)
	release(eh[1])
	reopened, rh := call(binary.LittleEndian.AppendUint64(append(open, 0), mid), logon, mapiTestUnused)
	code(reopened, 0)
	got, _ = call(mapiTestTags(7, 1, 0x001a001e, 0x0037001e), logon, rh[1])
	if len(got) < 7 || !bytes.Equal(got[6:], []byte("\x00"+class+"\x00new view\x00")) || count() != before+1 {
		t.Fatalf("reopened text: %x", got)
	}
	release(rh[1])
	verifyOutlookStreams(t, call, logon, folder, inbox, mid)
	verifyMAPIInboxSettings(t, call, folder, inbox)
	for _, name := range []string{"IPM.Configuration.MessageListSettings", "IPM.ExtendedRule.Message"} {
		out, edit := call(append(bytes.Clone(create), 1), folder, mapiTestUnused)
		code(out, 0)
		save := append(mapiTestTaggedText(1, 0x001a001f, name), 0x0c, 0, 0, 1, 2)
		out, _ = call(save, folder, edit[1])
		if len(out) != 23 {
			t.Fatalf("save %s %x", name, out)
		}
		code(out[8:], 0)
		release(edit[1])
		opened, reader := call(binary.LittleEndian.AppendUint64(append(bytes.Clone(open), 0), binary.LittleEndian.Uint64(out[15:])), logon, mapiTestUnused)
		code(opened, 0)
		props := mapiTestTags(7, 1, 0x65e20102, 0x65e30102, 0x30080040, 0x0e0b0102, 0x001a001f)
		props[5] = 0
		// The F9 read path. Compare the independent encodings of identity,
		// last modification time, class and lineage rather than just status.
		copyReq := []byte{0x4d, 0, 1, 2, 0, 0, 0x20, 0, 0, 9, 0, 0, 0x4e, 0, 2, 0xbe, 0xba, 0xff, 0x7f}
		fx, h := call(copyReq, logon, reader[1], mapiTestUnused)
		code(fx, 0)
		code(fx[6:], 0)
		if len(fx) < 21 || binary.LittleEndian.Uint16(fx[12:]) != 3 || int(binary.LittleEndian.Uint16(fx[19:])) != len(fx)-21 {
			t.Fatalf("invalid CopyTo %x", fx)
		}
		row, _ := call(append([]byte{1, 0, 2}, props...), h...)
		if len(row) < 41 || row[6] != 0 || !bytes.HasSuffix(row, append([]byte{0, 0}, mapiTestUTF16(name)...)) {
			t.Fatalf("incomplete F9 property row %s %x", name, row)
		}
		buf := fx[21:]
		offset := 7
		for _, tag := range []uint32{0x65e20102, 0x65e30102} {
			value := mapiTestSyncBinary(t, buf, tag)
			if offset+2+len(value) > len(row) || int(binary.LittleEndian.Uint16(row[offset:])) != len(value) || !bytes.Equal(row[offset+2:offset+2+len(value)], value) {
				t.Fatalf("inconsistent property %x", tag)
			}
			offset += 2 + len(value)
		}
		if offset+10 > len(row) || !bytes.Contains(buf, append([]byte{0x40, 0, 8, 0x30}, row[offset:offset+8]...)) ||
			!bytes.Equal(mapiTestSyncBinary(t, buf, 0x001a001f), row[offset+10:]) ||
			!bytes.HasSuffix(buf, []byte{3, 0, 0x16, 0x40, 13, 0, 18, 14, 3, 0, 0x16, 0x40, 13, 0, 19, 14}) {
			t.Fatalf("inconsistent F9 metadata: %x / %x", buf, row)
		}
		release(reader[1])
	}
}
