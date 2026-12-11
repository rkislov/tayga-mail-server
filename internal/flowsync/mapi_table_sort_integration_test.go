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
		_, err := store.InsertMessage(ctx, &storage.Message{MailboxID: box.ID, Subject: subject, InternalDate: time.Unix(int64(100+i), 0)})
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
	call([]byte{1, 0, 2, 1, 0, 1})
}
