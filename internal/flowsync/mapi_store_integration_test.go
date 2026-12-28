// SPDX-License-Identifier: Apache-2.0
package flowsync_test

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// Run through the actual MAPI/HTTP fixture for both database drivers.
func verifyMAPIStoreAndTransfer(t *testing.T, execute func([]byte) []byte, handles []uint32, fid, mid uint64, subject string) {
	t.Helper()
	le := binary.LittleEndian
	mapiASCII := func(b []byte, s string) []byte { return append(append(b, s...), 0) }
	mapiWords := func(word uint32) []byte { return le.AppendUint32(nil, word) }
	call := func(wire []byte, hs ...uint32) []byte {
		t.Helper()
		out, _ := mapiTestROPs(t, execute(mapiTestExecuteRequest(wire, 0x8008, false, hs...)))
		if len(out) < 6 || le.Uint32(out[2:]) != 0 {
			t.Fatalf("ROP %x: %x", wire[0], out)
		}
		return out
	}
	a := call([]byte{0x52, 0, 3}, handles...)
	if !bytes.Equal(a[6:], []byte{1, 0, 0, 0, 0, 0}) {
		t.Fatalf("attachments: %x", a)
	}
	logon := handles[0]
	if out := call([]byte{0x47, 0, 0}, logon); len(out) != 6 {
		t.Fatalf("spooler %x", out)
	}
	mail := le.AppendUint64(le.AppendUint64([]byte{0x51, 0, 0}, mid), fid)
	call(append(mapiASCII(mail, "IPM.Note"), 0, 0, 0, 0), logon)
	for _, wire := range [][]byte{le.AppendUint64(le.AppendUint64([]byte{0x34, 0, 0}, fid), mid), append(le.AppendUint64([]byte{0x48, 0, 0}, mid), 0)} {
		out, _ := mapiTestROPs(t, execute(mapiTestExecuteRequest(wire, 0x8008, false, logon)))
		if len(out) != 6 || le.Uint32(out[2:]) != 0x80040601 {
			t.Fatalf("already delivered message %x", out)
		}
	}
	set := mapiASCII(le.AppendUint64([]byte{0x26, 0, 0}, fid), "IPM.Test")
	get := mapiASCII([]byte{0x27, 0, 0}, "ipm.test.child")
	answer := call(append(set, get...), logon)
	if len(answer) < 21 || le.Uint64(answer[12:]) != fid || string(answer[20:]) != "IPM.Test\x00" {
		t.Fatalf("mapped class: %x", answer)
	}
	if out := call([]byte{0x68, 0, 0}, logon); le.Uint32(out[6:]) != 4 || !bytes.Contains(out, []byte("IPM.Test\x00")) {
		t.Fatalf("receive table %x", out)
	}
	call(mapiASCII(le.AppendUint64([]byte{0x26, 0, 0}, 0), "IPM.Test"), logon)
	if out := call(get, logon); string(out[14:]) != "IPM\x00" {
		t.Fatalf("prefix fallback %x", out)
	}
	if out := call(le.AppendUint64([]byte{0x42, 0, 0}, fid), logon); len(out) < 11 || string(out[10:len(out)-1]) != "/o=Tayga/ou=FlowSync/cn=Configuration/cn=Servers/cn=Tayga" {
		t.Fatalf("owning server %x", out)
	}
	if out := call(le.AppendUint64([]byte{0x45, 0, 0}, fid), logon); len(out) != 7 || out[6] != 0 {
		t.Fatalf("private store ghosted %x", out)
	}
	if out := call(append([]byte{0x6f, 0, 0}, []byte("SMTP\x00\x01")...), logon); !bytes.Equal(out[6:], []byte{1, 0, 0, 0, 0}) {
		t.Fatalf("address type options %x", out)
	}
	guid := bytes.Repeat([]byte{0x1a}, 16)
	id := append(bytes.Repeat([]byte{4}, 16), 1, 2, 3, 4, 5, 6, 0, 0)
	setData := append(bytes.Clone(guid), 0x52, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 5, 0)
	for i, chunk := range [][]byte{setData[:7], setData[7:]} {
		part := append([]byte{0x64, 0, 0}, id...)
		part = le.AppendUint32(append(part, byte(i)), uint32(i*7))
		part = append(le.AppendUint16(part, uint16(len(chunk))), chunk...)
		if i == 0 {
			part = append(part, guid...)
		}
		call(part, logon)
	}
	if out := call(append([]byte{0x61, 0, 0}, id...), logon); !bytes.Equal(out[6:], guid) {
		t.Fatalf("GUID %x", out)
	}
	if out := call(append([]byte{0x60, 0, 0}, guid...), logon); le.Uint16(out[6:]) != 1 || !bytes.Equal(out[8:], id) {
		t.Fatalf("LTIDs %x", out)
	}
	var recovered []byte
	for i := 0; i <= len(setData); i++ {
		read := append([]byte{0x63, 0, 0}, id...)
		read = le.AppendUint32(append(read, 0), uint32(len(recovered)))
		out := call(append(read, 6, 0), logon)
		if len(out) < 9 || int(le.Uint16(out[7:])) != len(out)-9 || len(out) > 15 {
			t.Fatalf("segment %x", out)
		}
		recovered = append(recovered, out[9:]...)
		if out[6] == 1 {
			break
		}
	}
	if !bytes.Equal(recovered, setData) {
		t.Fatalf("IDSET %x", recovered)
	}
	for _, folder := range []bool{false, true} {
		request := le.AppendUint64([]byte{0x4b, 0, 0, 1, 1, 0}, mid)
		if folder {
			request = []byte{0x4c, 0, 0, 1}
		}
		var flags byte
		if !folder {
			flags = 0x20
		}
		request = append(request, flags, 1, 0x86, 0, 1, 1, 0, 2, 0, 3, 0, 0x4e, 0, 1, 0xff, 0x7f, 0x01, 0, 1)
		result := call(request, handles[1], 0xffffffff)
		if len(result) < 27 || result[6] != 0x86 || result[12] != 0x4e || le.Uint16(result[18:]) != 3 || int(le.Uint16(result[25:])) != len(result)-27 {
			t.Fatalf("FastTransfer header: %x", result[:min(len(result), 34)])
		}
		payload := result[27:]
		if !folder {
			for _, tag := range []uint32{0x65e00102, 0x65e20102, 0x65e30102, 0x30080040, 0x3a120102} {
				if !bytes.Contains(payload, mapiWords(tag)) {
					t.Fatalf("missing SendEntryId field 0x%x", tag)
				}
			}
		}
		start, end := uint32(0x400c0003), uint32(0x400d0003)
		if folder {
			start, end = 0x40090003, 0x400b0003
		}
		if !bytes.HasPrefix(payload, mapiWords(start)) || !bytes.HasSuffix(payload, mapiWords(end)) || !bytes.Contains(payload, mapiTestUTF16(subject)) {
			t.Fatalf("FastTransfer payload %x", payload[:min(75, len(payload))])
		}
	}
}
