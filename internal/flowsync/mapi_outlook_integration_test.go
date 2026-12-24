// SPDX-License-Identifier: Apache-2.0
package flowsync_test

import (
	"bytes"
	"encoding/binary"
	"slices"
	"sync/atomic"
	"testing"
)

func verifyOutlookStreams(t *testing.T, call func([]byte, ...uint32) ([]byte, []uint32), logon, folder uint32, inbox, mid uint64) {
	t.Helper()
	check := func(row []byte, op byte, status uint32) {
		t.Helper()
		if len(row) < 6 || row[0] != op || binary.LittleEndian.Uint32(row[2:]) != status {
			t.Fatalf("expected %x status %08x, got %x", op, status, row)
		}
	}
	open := func(flags byte) uint32 {
		req := binary.LittleEndian.AppendUint64([]byte{3, 0, 0, 1, 0xff, 0x0f}, inbox)
		resp, h := call(binary.LittleEndian.AppendUint64(append(req, flags), mid), logon, mapiTestUnused)
		check(resp, 3, 0)
		return h[1]
	}
	stream := func(tag uint32, mode byte) []byte {
		return append(binary.LittleEndian.AppendUint32([]byte{0x2b, 0, 1, 2}, tag), mode)
	}
	const prop = 0x0e0b0102
	payload := []byte{0x01, 0, 0x80, 0xff, 0x42}
	edit := open(1)
	resp, _ := call(stream(0x65e20102, 2), logon, edit, mapiTestUnused)
	check(resp, 0x2b, 0x80070005)
	// SetProperties, OpenStream, SetStreamSize, WriteStream, CommitStream
	req := append(mapiTestTaggedText(1, 0x0037001f, "changed"), stream(prop, 2)...)
	req = binary.LittleEndian.AppendUint64(append(req, 0x2f, 0, 2), uint64(len(payload)))
	req = binary.LittleEndian.AppendUint16(append(req, 0x2d, 0, 2), uint16(len(payload)))
	req = append(req, payload...)
	resp, h := call(req, logon, edit, mapiTestUnused)
	check(resp, 0x0a, 0)
	check(resp[8:], 0x2b, 0)
	check(resp[18:], 0x2f, 0)
	check(resp[24:], 0x2d, 0)
	save := []byte{0x0c, 0, 0, 1, 2}
	resp, _ = call(save, logon, edit)
	check(resp, 0x0c, 0x80070005)
	resp, _ = call(append([]byte{0x5d, 0, 2}, save...), h...)
	check(resp, 0x5d, 0)
	check(resp[6:], 0x0c, 0)
	call([]byte{1, 0, 1}, logon, edit)
	read := open(0)
	resp, _ = call(stream(prop, 2), logon, read, mapiTestUnused)
	check(resp, 0x2b, 0x80070005)
	resp, _ = call(append(stream(prop, 0), 0x2c, 0, 2, 64, 0), logon, read, mapiTestUnused)
	check(resp, 0x2b, 0)
	check(resp[10:], 0x2c, 0)
	if len(resp) < 18 || !bytes.Equal(resp[18:], payload) {
		t.Fatalf("reopened view: %x", resp)
	}
	// Exercise the exact CopyTo/ReadProperties flags observed after F9.
	copyReq := []byte{0x4d, 0, 1, 2, 0, 0, 0x20, 0, 0, 9, 0, 0, 0x4e, 0, 2, 0xbe, 0xba, 0xff, 0x7f}
	resp, ch := call(copyReq, logon, read, mapiTestUnused)
	check(resp, 0x4d, 0)
	check(resp[6:], 0x4e, 0)
	if len(resp) < 21 || !bytes.Equal(mapiTestSyncBinary(t, resp[21:], prop), payload) {
		t.Fatalf("copy stream property %x", resp)
	}
	props := mapiTestTags(7, 1, 0x65e20102, 0x65e30102, 0x30080040, prop, 0x001a001f)
	props[5] = 0
	resp, _ = call(append([]byte{1, 0, 2}, props...), ch...)
	check(resp, 7, 0)
	if len(resp) < 7 || resp[6] != 0 || !bytes.Contains(resp, payload) {
		t.Fatalf("read properties after CopyTo %x", resp)
	}
	call([]byte{1, 0, 1}, logon, read)
	// Apply a restriction to private rows, query position, clear and retry.
	table := append([]byte{5, 0, 0, 1, 2}, mapiTestTags(0x12, 1, 0x674a0014)...)
	resp, th := call(table, folder, mapiTestUnused)
	check(resp, 5, 0)
	total := binary.LittleEndian.Uint32(resp[6:])
	if total < 2 {
		t.Fatalf("expected multiple views, have %d", total)
	}
	restrict := func(data []byte) []byte {
		return append(binary.LittleEndian.AppendUint16([]byte{0x14, 0, 1, 1}, uint16(len(data))), data...)
	}
	exists := binary.LittleEndian.AppendUint32([]byte{8}, prop)
	query := []byte{0x15, 0, 1, 0, 1, 5, 0}
	pos := []byte{0x17, 0, 1}
	resp, _ = call(append(append(restrict(exists), pos...), query...), th...)
	check(resp, 0x14, 0)
	check(resp[7:], 0x17, 0)
	check(resp[21:], 0x15, 0)
	if len(resp) != 39 || binary.LittleEndian.Uint32(resp[17:]) != 1 || binary.LittleEndian.Uint16(resp[28:]) != 1 || binary.LittleEndian.Uint64(resp[31:]) != mid {
		t.Fatalf("restricted private table: %x", resp)
	}
	resp, _ = call(restrict([]byte{8, 1}), th...)
	check(resp, 0x14, 0x80070057)
	resp, _ = call(pos, th...)
	if len(resp) != 14 || binary.LittleEndian.Uint32(resp[6:]) != 1 || binary.LittleEndian.Uint32(resp[10:]) != 1 {
		t.Fatalf("invalid filter replaced cursor %x", resp)
	}
	resp, _ = call(append(restrict(nil), pos...), th...)
	if len(resp) != 21 || binary.LittleEndian.Uint32(resp[13:]) != 0 || binary.LittleEndian.Uint32(resp[17:]) != total {
		t.Fatalf("cleared filter: %x", resp)
	}
	call([]byte{1, 0, 1}, th...)
}

func verifyTransportSend(t *testing.T, execute func([]byte) []byte, logon uint32, outbox uint64, ownerID string, attempts *atomic.Int32, submitted <-chan mapiTestSubmission) {
	t.Helper()
	call := func(req []byte, h ...uint32) ([]byte, []uint32) {
		t.Helper()
		return mapiTestROPs(t, execute(mapiTestExecuteRequest(req, 0x8008, false, h...)))
	}
	init := attempts.Load()
	create := append(binary.LittleEndian.AppendUint64([]byte{6, 0, 0, 1, 0xff, 0x0f}, outbox), 0)
	reply, h := call(create, logon, mapiTestUnused)
	if len(reply) != 7 || reply[2] != 0 {
		t.Fatalf("outbox create: %x", reply)
	}
	// A remote directory address with an explicit SMTP address alongside it.
	row := append([]byte{1, 2, 0, 0}, []byte("/o=External/ou=Office/cn=Recipients/cn=User")...)
	row = append(row, 0, 1, 0, 1, 0)
	row = append(row, mapiTestUTF16("invitee@example.test")...)
	rec := binary.LittleEndian.AppendUint32([]byte{0x0e, 0, 1, 1, 0}, 0x39fe001f)
	rec = append(rec, 1, 0, 1, 0, 0, 0, 1)
	rec = binary.LittleEndian.AppendUint16(rec, uint16(len(row)))
	rec = append(rec, row...)
	resp, _ := call(rec, h...)
	if !bytes.Equal(resp, []byte{0x0e, 1, 0, 0, 0, 0}) {
		t.Fatalf("remote recipient %x", resp)
	}
	send := []byte{0x4a, 0, 1}
	bad := bytes.Clone(rec)
	bad[15] = 0x70
	resp, _ = call(append(bad, send...), h...)
	if len(resp) != 12 || binary.LittleEndian.Uint32(resp[2:]) != 0x80040607 || binary.LittleEndian.Uint32(resp[8:]) != 0x80040607 || attempts.Load() != init {
		t.Fatalf("must not send after invalid recipient %x", resp)
	}
	// Both save and submit must fail closed until the rejected row is fixed.
	resp, _ = call([]byte{0x0c, 0, 0, 1, 2, 0x32, 0, 1, 0}, h...)
	if len(resp) != 12 || binary.LittleEndian.Uint32(resp[2:]) != 0x80040607 || binary.LittleEndian.Uint32(resp[8:]) != 0x80040607 || attempts.Load() != init {
		t.Fatalf("stale save/submit: %x", resp)
	}
	local := bytes.Replace(rec, []byte("/o=External/"), []byte("/o=Tayga/"), 1)
	binary.LittleEndian.PutUint16(local[16:], uint16(len(local)-18))
	resp, _ = call(local, h...)
	if len(resp) != 6 || binary.LittleEndian.Uint32(resp[2:]) != 0x80040607 {
		t.Fatalf("unknown local DN accepted %x", resp)
	}
	resp, _ = call(rec, h...)
	if len(resp) != 6 || resp[2] != 0 {
		t.Fatalf("recipient retry %x", resp)
	}
	// Previously delivered and other-transport rows must not enter the SMTP envelope.
	prefix := "/o=Tayga/ou=FlowSync/cn=Recipients/cn="
	already := append([]byte{1, 2, byte(len(prefix)), 0}, ownerID...)
	already = append(already, 0, 0, 0, 0)
	other := append([]byte{0x8b, 2}, mapiTestUTF16("other@example.test")...)
	other = append(other, 0, 0, 0)
	add := []byte{0x0e, 0, 1, 0, 0, 2, 0, 2, 0, 0, 0, 0x81}
	add = append(binary.LittleEndian.AppendUint16(add, uint16(len(already))), already...)
	add = append(add, 3, 0, 0, 0, 2)
	add = append(binary.LittleEndian.AppendUint16(add, uint16(len(other))), other...)
	resp, _ = call(add, h...)
	if !bytes.Equal(resp, []byte{0x0e, 1, 0, 0, 0, 0}) {
		t.Fatalf("delivery flags %x", resp)
	}
	execute(mapiTestExecuteRequest(append(bytes.Clone(send), 0xf0, 0, 1), 0x8008, false, h...))
	if attempts.Load() != init {
		t.Fatal("unvalidated transport batch was submitted")
	}
	for range 2 {
		resp, _ = call(send, h...)
		if !bytes.Equal(resp, []byte{0x4a, 1, 0, 0, 0, 0, 1}) {
			t.Fatalf("transport send %x", resp)
		}
	}
	if attempts.Load() != init+1 {
		t.Fatal("transport retry duplicated delivery")
	}
	select {
	case msg := <-submitted:
		if !slices.Equal(msg.recipients, []string{"invitee@example.test"}) {
			t.Fatalf("incorrect recipients %v", msg.recipients)
		}
	default:
		t.Fatal("no transport submission")
	}
	call([]byte{1, 0, 1}, h...)
}
