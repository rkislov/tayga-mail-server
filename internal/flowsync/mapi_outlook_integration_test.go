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
	// Exercise both seek directions, sparse extension and a combined
	// write/commit. Restore the initial payload before closing the stream.
	seek := func(origin byte, delta int64) []byte {
		return binary.LittleEndian.AppendUint64([]byte{0x2e, 0, 2, origin}, uint64(delta))
	}
	getSize := []byte{0x5e, 0, 2}
	res, _ := call(append(seek(2, 2), getSize...), h...)
	check(res, 0x2e, 0)
	check(res[14:], 0x5e, 0)
	if len(res) != 24 || binary.LittleEndian.Uint64(res[6:]) != 7 || binary.LittleEndian.Uint32(res[20:]) != 7 {
		t.Fatalf("sparse seek: %x", res)
	}
	res, _ = call(append(seek(1, -2), 0x2c, 0, 2, 2, 0), h...)
	if len(res) != 24 || !bytes.Equal(res[20:], []byte{2, 0, 0, 0}) {
		t.Fatalf("gap: %x", res)
	}
	for _, tc := range []struct {
		origin byte
		offset int64
		want   uint32
	}{
		{1, -8, 0x80030019}, {2, 1<<63 - 1, 0x80030019}, {3, 0, 0x80030057}, {0, 65536, 0x8007000e},
	} {
		res, _ = call(append(seek(tc.origin, tc.offset), seek(1, 0)...), h...)
		check(res, 0x2e, tc.want)
		check(res[6:], 0x2e, 0)
		if len(res) != 20 || binary.LittleEndian.Uint64(res[12:]) != 7 {
			t.Fatalf("failed seek moved cursor: %x", res)
		}
	}
	resize := binary.LittleEndian.AppendUint64([]byte{0x2f, 0, 2}, 0)
	write := append([]byte{0x90, 0, 2, 5, 0}, payload...)
	res, _ = call(append(append(resize, write...), save...), h...)
	check(res, 0x2f, 0)
	check(res[6:], 0x90, 0)
	if binary.LittleEndian.Uint16(res[12:]) != 5 {
		t.Fatalf("write count: %x", res)
	}
	check(res[14:], 0x0c, 0)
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
	// MS-OXCROPS 2.2.12.8 uses a one-byte CopyFlags field, in contrast
	// with the four bytes in CopyTo. Compare the entire transfer buffer.
	for _, level := range []byte{0, 1} {
		selectProps := []byte{0x69, 0, 1, 2, level, 0x0e, 9, 2, 0, 2, 1, 11, 14, 13, 0, 18, 14}
		resp, sel := call(append(selectProps, 0x4e, 0, 2, 0xff, 0x7f), logon, read, mapiTestUnused)
		check(resp, 0x69, 0)
		check(resp[6:], 0x4e, 0)
		expected := append([]byte{2, 1, 11, 14, 5, 0, 0, 0}, payload...)
		if level == 0 {
			expected = append(expected, 3, 0, 0x16, 0x40, 13, 0, 18, 14)
		}
		if len(resp) < 21 || !bytes.Equal(resp[21:], expected) {
			t.Fatalf("selected properties level %d: %x", level, resp)
		}
		call([]byte{1, 0, 2}, sel...)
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
	verifyViewProperties(t, call, logon, open)
	// MS-OXOCFG 3.1.4.2 closes the settings stream with Release, without
	// CommitStream. Only SaveChangesMessage makes the property durable.
	const dictionary = 0x7c070102
	xml := []byte(`<UserConfiguration><Info version="Outlook.12"/><Data/></UserConfiguration>`)
	writeDict := binary.LittleEndian.AppendUint16(append(stream(dictionary, 2), 0x2d, 0, 2), uint16(len(xml)))
	writeDict = append(append(writeDict, xml...), 1, 0, 2)
	readDict := mapiTestTags(7, 1, dictionary)
	wantDict := append(binary.LittleEndian.AppendUint16([]byte{7, 1, 0, 0, 0, 0, 0}, uint16(len(xml))), xml...)
	for _, persist := range []bool{false, true} {
		edit := open(1)
		ops := bytes.Clone(writeDict)
		if persist {
			ops = append(ops, save...)
		}
		resp, h := call(append(ops, readDict...), folder, edit, mapiTestUnused)
		check(resp, 0x2b, 0)
		check(resp[10:], 0x2d, 0)
		if h[2] != mapiTestUnused || binary.LittleEndian.Uint16(resp[16:]) != uint16(len(xml)) {
			t.Fatalf("dictionary write/release: %x %x", resp, h)
		}
		row := resp[18:]
		if persist {
			check(row, 0x0c, 0)
			row = row[15:]
		}
		if !bytes.Equal(row, wantDict) {
			t.Fatalf("released dictionary on edit handle: %x", row)
		}
		call([]byte{1, 0, 0}, edit)
		reader := open(0)
		got, _ := call(readDict, logon, reader)
		if !persist {
			if !bytes.Equal(got, []byte{7, 1, 0, 0, 0, 0, 1, 10, 15, 1, 4, 128}) {
				t.Fatalf("unsaved dictionary persisted: %x", got)
			}
		} else {
			fx, handles := call(copyReq, logon, reader, mapiTestUnused)
			check(fx, 0x4d, 0)
			check(fx[6:], 0x4e, 0)
			if !bytes.Equal(got, wantDict) || len(fx) < 21 || !bytes.Equal(mapiTestSyncBinary(t, fx[21:], dictionary), xml) {
				t.Fatalf("saved dictionary differs after reopening: %x / %x", got, fx)
			}
			call([]byte{1, 0, 2}, handles...)
		}
		call([]byte{1, 0, 0}, reader)
	}
	// Apply a restriction to private rows, query position, clear and retry.
	table := append([]byte{5, 0, 0, 1, 2}, mapiTestTags(0x12, 1, 0x674a0014)...)
	resp, th := call(table, folder, mapiTestUnused)
	check(resp, 5, 0)
	total := binary.LittleEndian.Uint32(resp[6:])
	if total < 2 {
		t.Fatalf("expected multiple views, have %d", total)
	}
	// Even after SetColumns(MID), return the dynamic, persisted stream tag
	// and ChangeKey. A following QueryPosition must still be aligned.
	cols, _ := call([]byte{0x37, 0, 1, 0x17, 0, 1}, th...)
	check(cols, 0x37, 0)
	countCols := int(binary.LittleEndian.Uint16(cols[6:]))
	if len(cols) != 8+4*countCols+14 {
		t.Fatalf("QueryColumnsAll length %x", cols)
	}
	seenCols := map[uint32]bool{}
	for i := 0; i < countCols; i++ {
		tag := binary.LittleEndian.Uint32(cols[8+4*i:])
		if seenCols[tag] {
			t.Fatalf("duplicate column %08x", tag)
		}
		seenCols[tag] = true
	}
	check(cols[8+4*countCols:], 0x17, 0)
	if !seenCols[prop] || !seenCols[0x65e20102] || !seenCols[0x674a0014] || binary.LittleEndian.Uint32(cols[14+4*countCols:]) != 0 {
		t.Fatalf("QueryColumnsAll %x", cols)
	}
	// The table is synchronous, so Abort has no work; its failure must
	// not consume the next ROP or reset the fractional cursor.
	for _, tc := range []struct{ num, den, position uint32 }{
		{1, 2, (total + 1) / 2}, {2, 1, total}, {0, 3, 0},
	} {
		seekRow := binary.LittleEndian.AppendUint32([]byte{0x1a, 0, 1}, tc.num)
		seekRow = binary.LittleEndian.AppendUint32(seekRow, tc.den)
		res, _ := call(append(seekRow, 0x16, 0, 1, 0x38, 0, 1, 0x17, 0, 1), th...)
		check(res, 0x1a, 0)
		check(res[6:], 0x16, 0)
		check(res[13:], 0x38, 0x80040114)
		check(res[19:], 0x17, 0)
		if len(res) != 33 || res[12] != 0 || binary.LittleEndian.Uint32(res[25:]) != tc.position {
			t.Fatalf("fraction %d/%d: %x", tc.num, tc.den, res)
		}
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

func verifyTransportSend(t *testing.T, execute func([]byte) []byte, logon uint32, outbox uint64, ownerID, ownerEmail string, attempts *atomic.Int32, submitted <-chan mapiTestSubmission) {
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

	// Fresh Outlook Outbox: two SetProps, ModifyRecipients, SetProps,
	// TransportSend. No network traffic, all submissions hit the test sink.
	localRow := bytes.Clone(already)
	localRow[0] |= 0x80
	// A row flagged for a provider in an earlier Execute never authorizes
	// a later send. An explicit provider also wins over local EX resolution.
	rowWithProvider := append(bytes.Clone(localRow[:len(localRow)-3]), 1, 0, 0, 1)
	assigned := binary.LittleEndian.AppendUint32([]byte{0x0e, 0, 1, 1, 0}, 0x0e0f000b)
	assigned = append(assigned, 1, 0, 1, 0, 0, 0, 1)
	assigned = append(binary.LittleEndian.AppendUint16(assigned, uint16(len(rowWithProvider))), rowWithProvider...)
	_, fresh := call(create, logon, mapiTestUnused)
	before := attempts.Load()
	blocked, _ := call(append(assigned, send...), fresh...)
	if len(blocked) != 12 || binary.LittleEndian.Uint32(blocked[2:]) != 0 || binary.LittleEndian.Uint32(blocked[8:]) != 0x80040607 || attempts.Load() != before {
		t.Fatalf("explicit transport assignment %x", blocked)
	}
	cached := binary.LittleEndian.AppendUint16([]byte{0x0e, 0, 1, 0, 0, 1, 0, 1, 0, 0, 0, 1}, uint16(len(localRow)))
	changed, _ := call(append(cached, localRow...), fresh...)
	blocked, _ = call(send, fresh...)
	if !bytes.Equal(changed, []byte{0x0e, 1, 0, 0, 0, 0}) || len(blocked) != 6 || binary.LittleEndian.Uint32(blocked[2:]) != 0x80040607 || attempts.Load() != before {
		t.Fatalf("cached EX handoff %x / %x", changed, blocked)
	}
	call([]byte{1, 0, 1}, fresh...)
	for _, tc := range []struct {
		name string
		row  []byte
		kind byte
		ok   bool
	}{
		{"earlier delivery", localRow, 0x81, false},
		{"other SMTP provider", other, 1, false},
		{"deletion", nil, 1, false},
		{"local EX handoff", localRow, 1, true},
	} {
		before := attempts.Load()
		result, handles := call(create, logon, mapiTestUnused)
		if len(result) != 7 || result[2] != 0 {
			t.Fatalf("create %s: %x", tc.name, result)
		}
		change := binary.LittleEndian.AppendUint16([]byte{0x0e, 0, 1, 0, 0, 1, 0, 1, 0, 0, 0, tc.kind}, uint16(len(tc.row)))
		change = append(change, tc.row...)
		batch := append(mapiTestTaggedText(1, 0x0037001f, "fixture"), mapiTestTaggedText(1, 0x1000001f, "fixture")...)
		batch = append(batch, change...)
		batch = append(batch, mapiTestTaggedText(1, 0x0037001f, "fixture")...)
		result, _ = call(append(batch, send...), handles...)
		if len(result) < 36 || result[16] != 0x0e || binary.LittleEndian.Uint32(result[18:]) != 0 || result[30] != 0x4a {
			t.Fatalf("handoff %s: %x", tc.name, result)
		}
		if !tc.ok {
			if binary.LittleEndian.Uint32(result[32:]) != 0x80040607 || attempts.Load() != before {
				t.Fatalf("unexpected submission %s %x", tc.name, result)
			}
		} else {
			if len(result) != 37 || !bytes.Equal(result[30:], []byte{0x4a, 1, 0, 0, 0, 0, 1}) {
				t.Fatalf("local send %x", result)
			}
			retry, _ := call(send, handles...)
			if !bytes.Equal(retry, result[30:]) || attempts.Load() != before+1 {
				t.Fatalf("non-idempotent handoff %x", retry)
			}
			select {
			case msg := <-submitted:
				if !slices.Equal(msg.recipients, []string{ownerEmail}) {
					t.Fatalf("wrong local recipients %v", msg.recipients)
				}
			default:
				t.Fatal("no local submission")
			}
		}
		call([]byte{1, 0, 1}, handles...)
	}
}

// MS-OXOCFG 2.2.6. Test the metadata as a property bag. The server
// must preserve client data exactly without interpreting a view definition.
func verifyViewProperties(t *testing.T, call func([]byte, ...uint32) ([]byte, []uint32), logon uint32, open func(byte) uint32) {
	t.Helper()
	const name = 0x7006001f
	edit := open(1)
	request := mapiTestTaggedText(1, name, "View")
	version := []byte{0x0a, 0, 1, 10, 0, 1, 0, 3, 0, 7, 0x70, 8, 0, 0, 0}
	row, _ := call(append(append(request, version...), 9, 0, 1), logon, edit)
	if len(row) < 24 || row[16] != 9 || len(row) != 24+4*int(binary.LittleEndian.Uint16(row[22:])) ||
		!bytes.Contains(row[24:], []byte{31, 0, 6, 0x70, 3, 0, 7, 0x70}) {
		t.Fatalf("property list %x", row)
	}
	// Verify native type + value, followed by a missing property.
	query := mapiTestTags(7, 1, name&0xffff0000, 0x70070000, 0x7fee0000)
	row, _ = call(query, logon, edit)
	want := append([]byte{7, 1, 0, 0, 0, 0, 1, 31, 0, 0}, mapiTestUTF16("View")...)
	want = append(want, 3, 0, 0, 8, 0, 0, 0, 10, 0, 10, 15, 1, 4, 128)
	if !bytes.Equal(row, want) {
		t.Fatalf("typed flagged properties %x", row)
	}
	query = mapiTestTags(7, 1, name&0xffff0000)
	query[5] = 0
	row, _ = call(query, logon, edit)
	if !bytes.Equal(row, []byte{7, 1, 0, 0, 0, 0, 0, 30, 0, 'V', 'i', 'e', 'w', 0}) {
		t.Fatalf("String8 %x", row)
	}
	row, _ = call([]byte{8, 0, 1, 4, 0, 1, 0}, logon, edit)
	if len(row) < 8 || row[0] != 8 || !bytes.Contains(row[8:], []byte{10, 0, 6, 0x70, 14, 0, 7, 128, 3, 0, 7, 0x70, 8, 0, 0, 0}) {
		t.Fatalf("size limit %x", row)
	}
	// Deleting an editable field in a mixed set must report the original
	// index for the protected ChangeKey. Neither change may leak on release.
	remove := []byte{11, 0, 1, 2, 0, 31, 0, 6, 0x70, 2, 1, 0xe2, 0x65}
	row, _ = call(append(remove, mapiTestTags(7, 1, name)...), logon, edit)
	if !bytes.Equal(row, []byte{11, 1, 0, 0, 0, 0, 1, 0, 1, 0, 2, 1, 0xe2, 0x65, 5, 0, 7, 128, 7, 1, 0, 0, 0, 0, 1, 10, 15, 1, 4, 128}) {
		t.Fatalf("delete problems %x", row)
	}
	call([]byte{1, 0, 1}, logon, edit)
	ro := open(0)
	row, _ = call(append(remove, mapiTestTags(7, 1, 0x70070003)...), logon, ro)
	if !bytes.Equal(row, []byte{11, 1, 5, 0, 7, 128, 7, 1, 0, 0, 0, 0, 1, 10, 15, 1, 4, 128}) {
		t.Fatalf("read-only view or unsaved changes %x", row)
	}
	call([]byte{1, 0, 1}, logon, ro)
}
