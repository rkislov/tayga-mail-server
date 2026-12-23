// SPDX-License-Identifier: Apache-2.0
package flowsync_test

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

func verifyMAPITableSorting(t *testing.T, execute func([]byte) []byte, store storage.Driver, user *storage.User, name string, logon uint32) {
	t.Helper()
	ctx := t.Context()
	box, err := store.GetMailbox(ctx, user.ID, name)
	if err != nil {
		t.Fatal(err)
	}
	for i, subject := range []string{"Bravo", "alpha", "Charlie"} {
		sender, flags := "alice@example.test", ""
		if i == 2 {
			sender = "bob@example.test"
		} else if i == 1 {
			flags = `\Seen`
		}
		_, err := store.InsertMessage(ctx, &storage.Message{MailboxID: box.ID, Subject: subject, FromAddr: sender,
			Flags: flags, InternalDate: time.Unix(int64(100+i), 0)})
		if err != nil {
			t.Fatal(err)
		}
	}
	open := append(mapiTestOpenFolder(mapiTestSyncFID(user, "folder", box.ID), 0, 1), 0x05, 0, 1, 2, 0)
	open = binary.LittleEndian.AppendUint32(append(open, 0x12, 0, 2, 0, 1, 0), 0x0037001f)
	openReply, handles := mapiTestROPs(t, execute(mapiTestExecuteRequest(open, 0x8008, false, logon, mapiTestUnused, mapiTestUnused)))
	if handles[2] == mapiTestUnused {
		t.Fatalf("sort fixture contents table failed to open: %x", openReply)
	}
	call := func(request []byte) []byte {
		t.Helper()
		out, _ := mapiTestROPs(t, execute(mapiTestExecuteRequest(request, 0x8008, false, handles...)))
		return out
	}
	sortAndRead := func(tag uint32, direction byte, want string) {
		t.Helper()
		sort := binary.LittleEndian.AppendUint32([]byte{0x13, 0, 2, 0, 1, 0, 0, 0, 0, 0}, tag)
		out := call(append(sort, direction, 0x15, 0, 2, 0, 1, 1, 0))
		if len(out) < 17 || !bytes.Equal(out[:7], []byte{0x13, 2, 0, 0, 0, 0, 0}) ||
			!bytes.Equal(out[17:], mapiTestUTF16(want)) {
			t.Fatalf("sort 0x%x with order %d returned %x, expected %q", tag, direction, out, want)
		}
	}
	sortAndRead(0x0037001f, 0, "alpha")
	if out := call([]byte{0x15, 0, 2, 0, 1, 1, 0}); len(out) < 10 || !bytes.Equal(out[10:], mapiTestUTF16("Bravo")) {
		t.Fatalf("sorted second page = %x", out)
	}
	sortAndRead(0x0037001e, 1, "Charlie")
	sortAndRead(0x0e060040, 0, "Bravo")
	sortAndRead(0x0e060040, 1, "Charlie")
	verifyMAPIFindRow(t, call)
	verifyMAPICategorizedRows(t, call)
	call([]byte{1, 0, 2, 1, 0, 1})
}

func verifyMAPICategorizedRows(t *testing.T, call func([]byte) []byte) {
	t.Helper()
	success := func(out []byte, rop byte) {
		t.Helper()
		if len(out) < 6 || out[0] != rop || binary.LittleEndian.Uint32(out[2:]) != 0 {
			t.Fatalf("ROP %02x failed: %x", rop, out)
		}
	}
	columns := func(tags ...uint32) {
		t.Helper()
		req := binary.LittleEndian.AppendUint16([]byte{0x12, 0, 2, 0}, uint16(len(tags)))
		for _, tag := range tags {
			req = binary.LittleEndian.AppendUint32(req, tag)
		}
		success(call(req), 0x12)
	}
	sort := func(levels, expanded uint16, orders ...[2]uint32) {
		t.Helper()
		req := binary.LittleEndian.AppendUint16([]byte{0x13, 0, 2, 0}, uint16(len(orders)))
		req = binary.LittleEndian.AppendUint16(req, levels)
		req = binary.LittleEndian.AppendUint16(req, expanded)
		for _, key := range orders {
			req = append(binary.LittleEndian.AppendUint32(req, key[0]), byte(key[1]))
		}
		success(call(req), 0x13)
	}
	query := func() []byte {
		t.Helper()
		out := call([]byte{0x15, 0, 2, 0, 1, 1, 0})
		success(out, 0x15)
		if len(out) < 18 || binary.LittleEndian.Uint16(out[7:]) != 1 || out[9] != 0 {
			t.Fatalf("unexpected categorized row: %x", out)
		}
		return out[10:]
	}
	categoryAction := func(rop byte, id uint64, limit uint16) []byte {
		t.Helper()
		req := []byte{rop, 0, 2}
		if rop == 0x59 {
			req = binary.LittleEndian.AppendUint16(req, limit)
		}
		return call(binary.LittleEndian.AppendUint64(req, id))
	}
	columns(0x0ff50003, 0x30050003, 0x674d0014, 0x36020003, 0x36030003, 0x0c1a001f)
	sort(1, 0, [2]uint32{0x0c1a001f, 0}, [2]uint32{0x0e060040, 1})
	header := query()
	if len(header) < 24 || binary.LittleEndian.Uint32(header) != 4 ||
		binary.LittleEndian.Uint32(header[4:]) != 0 || binary.LittleEndian.Uint32(header[16:]) != 2 ||
		binary.LittleEndian.Uint32(header[20:]) != 1 || !bytes.Equal(header[24:], mapiTestUTF16("alice@example.test")) {
		t.Fatalf("collapsed category or counts are incorrect: %x", header)
	}
	id := binary.LittleEndian.Uint64(header[8:])
	stateReq := append(binary.LittleEndian.AppendUint64([]byte{0x6b, 0, 2}, id), 0, 0, 0, 0)
	saved := call(stateReq)
	success(saved, 0x6b)
	if len(saved) < 28 || int(binary.LittleEndian.Uint16(saved[6:])) != len(saved)-8 {
		t.Fatalf("invalid collapse state: %x", saved)
	}
	columns(0x0ff50003, 0x30050003, 0x674d0014, 0x0037001f)
	expanded := categoryAction(0x59, id, 1)
	success(expanded, 0x59)
	if len(expanded) < 29 || binary.LittleEndian.Uint32(expanded[6:]) != 2 ||
		binary.LittleEndian.Uint16(expanded[10:]) != 1 || expanded[12] != 0 ||
		binary.LittleEndian.Uint32(expanded[13:]) != 1 || binary.LittleEndian.Uint32(expanded[17:]) != 1 ||
		!bytes.Equal(expanded[29:], mapiTestUTF16("alpha")) {
		t.Fatalf("expanded category did not return the newest leaf: %x", expanded)
	}
	if out := call([]byte{0x17, 0, 2}); len(out) != 14 || binary.LittleEndian.Uint32(out[6:]) != 3 || binary.LittleEndian.Uint32(out[10:]) != 4 {
		t.Fatalf("wrong visible count or cursor after expand: %x", out)
	}
	collapsed := categoryAction(0x5a, id, 0)
	success(collapsed, 0x5a)
	if len(collapsed) != 10 || binary.LittleEndian.Uint32(collapsed[6:]) != 2 {
		t.Fatalf("collapse did not hide both leaves: %x", collapsed)
	}
	restored := call(append([]byte{0x6c, 0, 2}, saved[6:]...))
	success(restored, 0x6c)
	if len(restored) != 12 || binary.LittleEndian.Uint16(restored[6:]) != 4 {
		t.Fatalf("collapse state did not return a bookmark: %x", restored)
	}
	bookmark := restored[6:]
	seek := append(append([]byte{0x19, 0, 2}, bookmark...), 0, 0, 0, 0, 1)
	success(call(seek), 0x19)
	columns(0x0ff50003, 0x30050003, 0x674d0014, 0x0c1a001f)
	if row := query(); binary.LittleEndian.Uint64(row[8:]) != id || binary.LittleEndian.Uint32(row) != 4 {
		t.Fatalf("bookmark did not return to the restored header: %x", row)
	}
	success(call(append([]byte{0x89, 0, 2}, bookmark...)), 0x89)
	if out := call(seek); len(out) != 6 || binary.LittleEndian.Uint32(out[2:]) != 0x80040405 {
		t.Fatalf("freed bookmark stayed usable: %x", out)
	}

	sort(2, 1, [2]uint32{0x0c1a001f, 0}, [2]uint32{0x0037001f, 0})
	top, nested := query(), query()
	if binary.LittleEndian.Uint32(top) != 3 || binary.LittleEndian.Uint32(nested) != 4 ||
		binary.LittleEndian.Uint32(nested[4:]) != 1 || !bytes.Equal(nested[16:], mapiTestUTF16("alice@example.test")) {
		t.Fatalf("initial expanded depth or parent property incorrect: %x %x", top, nested)
	}
	sort(1, 0, [2]uint32{0x0c1a001f, 0}, [2]uint32{0x0e060040, 4})
	if row := query(); !bytes.Equal(row[16:], mapiTestUTF16("bob@example.test")) {
		t.Fatalf("CategoryMaximum did not sort by latest mail: %x", row)
	}
}

func verifyMAPIFindRow(t *testing.T, call func([]byte) []byte) {
	t.Helper()
	find := func(backward, origin byte, filter []byte) []byte {
		req := binary.LittleEndian.AppendUint16([]byte{0x4f, 0, 2, backward}, uint16(len(filter)))
		return append(append(req, filter...), origin, 0, 0)
	}
	text := func(s string) []byte {
		leaf := []byte{3, 2, 0, 1, 0, 0x1f, 0, 0x37, 0, 0x1f, 0, 0x37, 0}
		return append(leaf, mapiTestUTF16(s)...)
	}
	expect := func(row []byte, subject string) {
		t.Helper()
		want := append([]byte{0x4f, 2, 0, 0, 0, 0, 0, 1, 0}, mapiTestUTF16(subject)...)
		if !bytes.Equal(row, want) {
			t.Fatalf("FindRow = %x, expected %x", row, want)
		}
	}
	// Require both a case-insensitive prefix and an unread message.
	filter := append([]byte{0, 2, 0, 6, 0, 3, 0, 7, 0x0e, 1, 0, 0, 0}, text("br")...)
	expect(call(find(0, 0, filter)), "Bravo")
	if row := call([]byte{0x15, 0, 2, 0, 1, 1, 0}); len(row) < 10 || !bytes.Equal(row[10:], mapiTestUTF16("Bravo")) {
		t.Fatalf("FindRow cursor: %x", row)
	}
	expect(call(find(1, 2, []byte{8, 0x1f, 0, 0x37, 0})), "Bravo")
	expect(call(find(1, 1, []byte{4, 4, 0xb, 0, 0x69, 0x0e, 0xb, 0, 0x69, 0x0e, 1})), "alpha")
	req := append(find(0, 0, text("absent")), find(0, 0, text("CHAR"))...)
	out := call(req)
	if len(out) < 6 || binary.LittleEndian.Uint32(out[2:]) != 0x8004010f {
		t.Fatalf("no match: %x", out)
	}
	expect(out[6:], "Charlie")
	for _, bad := range [][]byte{{0, 255, 255}, {3}, {8, 1, 2, 3, 4, 5}, bytes.Repeat([]byte{2}, 19)} {
		out = call(append(find(0, 0, bad), find(0, 0, text("a"))...))
		if len(out) < 6 || binary.LittleEndian.Uint32(out[2:]) == 0 {
			t.Fatalf("bad filter: %x", out)
		}
		expect(out[6:], "alpha")
	}
	sort := binary.LittleEndian.AppendUint32([]byte{0x13, 0, 2, 0, 1, 0, 0, 0, 0, 0}, 0x0037001f)
	out = call(append(append(sort, 0), find(0, 0, text("b"))...))
	if len(out) < 7 {
		t.Fatalf("sort/find response: %x", out)
	}
	expect(out[7:], "Bravo")
}
