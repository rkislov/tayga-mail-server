// SPDX-License-Identifier: Apache-2.0
package flowsync_test

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func verifyMAPIFolderProperties(t *testing.T, execute func([]byte) []byte, logonHandle uint32, inboxID uint64) {
	t.Helper()
	const (
		unused      = 0xffffffff
		folderFlags = 0x36da0102
		folderID    = 0x67480014
		renEntryIDs = 0x36d81102
	)
	open := append(binary.LittleEndian.AppendUint64([]byte{0x02, 0, 0, 1}, inboxID), 0)
	read := func(tag uint32) []byte {
		return binary.LittleEndian.AppendUint32([]byte{0x07, 0, 1, 0, 0, 1, 0, 1, 0}, tag)
	}
	set := func(block []byte) []byte {
		return append(binary.LittleEndian.AppendUint16([]byte{0x0a, 0, 1}, uint16(len(block))), block...)
	}
	ops := append(bytes.Clone(open), read(folderID)...)
	response, handles := mapiTestROPs(t, execute(mapiTestExecuteRequest(ops, 0x8008, true, logonHandle, unused)))
	if len(response) != 23 || handles[1] == unused {
		t.Fatalf("open Inbox and get FID = %x, handles = %v", response, handles)
	}
	flags := []byte{6, 0, 1, 4, 4, 0, 0, 0}
	entries := []byte{2, 0, 0, 0, 0, 0, 0, 0}
	block := binary.LittleEndian.AppendUint32([]byte{3, 0}, folderFlags)
	block = append(block, flags...)
	block = binary.LittleEndian.AppendUint32(block, renEntryIDs)
	block = append(block, entries...)
	block = binary.LittleEndian.AppendUint32(block, folderID)
	block = binary.LittleEndian.AppendUint64(block, inboxID+1)
	response, _ = mapiTestROPs(t, execute(mapiTestExecuteRequest(set(block), 0x8008, true, handles...)))
	expected := binary.LittleEndian.AppendUint32([]byte{0x0a, 1, 0, 0, 0, 0, 1, 0, 2, 0}, folderID)
	expected = binary.LittleEndian.AppendUint32(expected, 0x8004011a)
	if !bytes.Equal(response, expected) {
		t.Fatalf("write folder metadata and reject computed FID = %x, want %x", response, expected)
	}
	response, handles = mapiTestROPs(t, execute(mapiTestExecuteRequest(
		append(bytes.Clone(open), append(read(folderFlags), read(renEntryIDs)...)...), 0x8008, false, logonHandle, unused)))
	expected = append([]byte{0x02, 1, 0, 0, 0, 0, 0, 0, 0x07, 1, 0, 0, 0, 0, 0}, flags...)
	expected = append(expected, 0x07, 1, 0, 0, 0, 0, 0)
	expected = append(expected, entries...)
	if !bytes.Equal(response, expected) {
		t.Fatalf("reopened folder properties = %x, want %x", response, expected)
	}
	replacement := binary.LittleEndian.AppendUint32([]byte{1, 0}, folderFlags)
	replacement = append(replacement, 1, 0, 0xff)
	bad := append(set(replacement), 0x07, 0) // Truncated ROP after a valid write.
	reply := execute(mapiTestExecuteRequest(bad, 0x8008, false, handles...))
	if len(reply) != 8 || binary.LittleEndian.Uint32(reply) != 0x4b6 {
		t.Fatalf("malformed Execute = %x", reply)
	}
	response, _ = mapiTestROPs(t, execute(mapiTestExecuteRequest(read(folderFlags), 0x8008, false, handles...)))
	if !bytes.Equal(response, append([]byte{0x07, 1, 0, 0, 0, 0, 0}, flags...)) {
		t.Fatalf("malformed Execute changed persisted flags = %x", response)
	}
}
