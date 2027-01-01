// SPDX-License-Identifier: Apache-2.0
package flowsync_test

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// Exercise a cached client which saw four successful saves before its
// immediate property reads failed. No actual user property data is needed.
func verifyMAPIInboxSettings(t *testing.T, call func([]byte, ...uint32) ([]byte, []uint32), folder uint32, inbox uint64) {
	t.Helper()
	t.Log("cached Inbox FAI reconciliation")
	const class = "IPM.Configuration.MessageListSettings"
	check := func(row []byte, op byte) {
		t.Helper()
		if len(row) < 6 || row[0] != op || binary.LittleEndian.Uint32(row[2:]) != 0 {
			t.Fatalf("ROP %02x: %x", op, row)
		}
	}
	release := func(h uint32) { call([]byte{1, 0, 0}, h) }
	count := func() uint32 {
		t.Helper()
		reply, _ := call(mapiTestTags(7, 0, 0x36170003), folder)
		check(reply, 7)
		if len(reply) != 11 || reply[6] != 0 {
			t.Fatalf("FAI count %x", reply)
		}
		return binary.LittleEndian.Uint32(reply[7:])
	}
	before := count()
	var mids [][]byte
	for range 4 {
		req := binary.LittleEndian.AppendUint64([]byte{6, 0, 0, 1, 0xff, 0x0f}, inbox)
		res, h := call(append(req, 1), folder, mapiTestUnused)
		check(res, 6)
		set := mapiTestTaggedText(1, 0x001a001f, class)
		set = append(set, 0x0a, 0, 1, 10, 0, 1, 0, 3, 0, 6, 0x7c, 0, 0, 0, 0)
		res, _ = call(append(set, 0x0c, 0, 0, 1, 2), folder, h[1])
		if len(res) != 31 {
			t.Fatalf("settings save %x", res)
		}
		check(res, 10)
		check(res[8:], 10)
		check(res[16:], 12)
		mids = append(mids, bytes.Clone(res[25:31]))
		release(h[1])
	}
	if count() != before+1 {
		t.Fatal("settings duplicates in table count")
	}
	download := func(state map[uint32][]byte) ([]byte, map[uint32][]byte) {
		t.Helper()
		res, h := call([]byte{0x70, 0, 0, 1, 1, 1, 0x11, 0, 0, 0, 1, 0, 0, 0, 0, 0}, folder, mapiTestUnused)
		check(res, 0x70)
		defer release(h[1])
		mapiTestUploadCheckpoint(t, call, h[1], state)
		res, _ = call([]byte{0x4e, 0, 0, 0xbe, 0xba, 0xff, 0x7f}, h[1])
		check(res, 0x4e)
		if len(res) < 15 || binary.LittleEndian.Uint16(res[6:]) != 3 {
			t.Fatal("incomplete FAI sync")
		}
		return splitMAPITestSync(t, res[15:])
	}
	full, state := download(nil)
	if bytes.Count(full, mapiTestUTF16(class)) != 1 {
		t.Fatal("full sync should contain one list settings object")
	}
	given := state[0x40170003]
	if len(given) < 18 {
		t.Fatal("missing replica")
	}
	// Add only the three extra MIDs to the IDSETGIVEN obtained from the server.
	extra := bytes.Clone(given[:len(given)-1])
	for _, id := range mids[1:] {
		extra = append(append(extra, 6), id...)
	}
	stale := append(extra, 0)
	state[0x40170003] = stale
	delta, next := download(state)
	if !bytes.Equal(next[0x40170003], given) || bytes.Contains(delta, mapiTestUTF16(class)) || bytes.Contains(delta, []byte{2, 1, 0xe5, 0x67}) {
		t.Fatal("wrong settings delta")
	}
	retired := mapiTestSyncBinary(t, delta, 0x40210102)
	expected := append([]byte{1, 0, 0x52}, mids[1]...)
	expected = append(append(expected, mids[3]...), 0)
	if !bytes.Equal(expected, retired) {
		t.Fatalf("retired %x, expected %x", retired, expected)
	}
	if again, _ := download(next); len(again) != 0 {
		t.Fatalf("repeated sync should be empty, got %d bytes", len(again))
	}
}
