// SPDX-License-Identifier: Apache-2.0
package flowsync_test

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/tayga/tms/internal/storage"
)

func verifyMAPICreateFolder(t *testing.T, execute func([]byte) []byte, store storage.Driver, user string, logonHandle uint32, root, ipm uint64) uint64 {
	t.Helper()
	const unused = 0xffffffff
	open := func(fid uint64) []byte {
		return append(binary.LittleEndian.AppendUint64([]byte{0x02, 0, 0, 1}, fid), 0)
	}
	create := func(parent, output, folderType, reuse byte, name, comment string) []byte {
		rop := append([]byte{0x1c, 0, parent, output, folderType, 1, reuse, 0}, mapiTestUTF16(name)...)
		return append(rop, mapiTestUTF16(comment)...)
	}
	run := func(rops []byte, handles ...uint32) ([]byte, []uint32) {
		return mapiTestROPs(t, execute(mapiTestExecuteRequest(rops, 0x8008, false, handles...)))
	}
	const folderName = "Папка Outlook"
	const comment = "Проверка MAPI"
	ops := append(open(ipm), create(1, 2, 1, 0, folderName, comment)...)
	ops = append(ops, create(2, 3, 1, 0, "Nested", "")...)
	ops = append(ops, []byte{7, 0, 2, 0, 0, 1, 0, 1, 0}...)
	ops = binary.LittleEndian.AppendUint32(ops, 0x3004001f)
	response, handles := run(ops, logonHandle, unused, unused, unused)
	startComment := 8 + 15 + 15 + 7
	if len(response) != startComment+len(mapiTestUTF16(comment)) ||
		response[8] != 0x1c || response[23] != 0x1c || handles[2] == unused || handles[3] == unused ||
		!bytes.Equal(response[startComment:], mapiTestUTF16(comment)) {
		t.Fatalf("create nested folders and read comment = %x; handles=%v", response, handles)
	}
	fid := binary.LittleEndian.Uint64(response[14:])
	if _, err := store.GetMailbox(t.Context(), user, folderName+"/Nested"); err != nil {
		t.Fatal(err)
	}
	response, _ = run(create(1, 2, 1, 0, folderName, ""), logonHandle, handles[1], unused)
	if !bytes.Equal(response, []byte{0x1c, 2, 4, 6, 4, 128}) {
		t.Fatalf("duplicate folder = %x", response)
	}
	response, _ = run(create(1, 2, 1, 1, "папка outlook", ""), logonHandle, handles[1], unused)
	if len(response) != 17 || binary.LittleEndian.Uint64(response[6:]) != fid || response[14] != 1 {
		t.Fatalf("open existing folder by name = %x", response)
	}
	ops = append(open(root), create(1, 2, 2, 1, "Private Search", "")...)
	response, handles = run(ops, logonHandle, unused, unused)
	if len(response) != 23 || response[22] != 0 || handles[2] == unused {
		t.Fatalf("create private search folder = %x, handles = %v", response, handles)
	}
	searchID := binary.LittleEndian.Uint64(response[14:])
	if _, err := store.GetMailbox(t.Context(), user, "Private Search"); err != storage.ErrNotFound {
		t.Fatalf("search folder must have no IMAP mailbox, got %v", err)
	}
	bad := append(create(1, 2, 1, 0, "Interrupted", ""), 0x07, 0)
	reply := execute(mapiTestExecuteRequest(bad, 0x8008, false, logonHandle, handles[1], unused))
	if !bytes.Equal(reply, []byte{0xb6, 4, 0, 0, 0, 0, 0, 0}) {
		t.Fatalf("malformed chained request = %x", reply)
	}
	response, _ = run(create(1, 2, 1, 0, "Interrupted", ""), logonHandle, handles[1], unused)
	if len(response) != 15 || response[14] != 0 {
		t.Fatalf("malformed request persisted its first ROP: %x", response)
	}
	return searchID
}
