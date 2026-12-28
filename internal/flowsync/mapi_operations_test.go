// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"github.com/tayga/tms/internal/storage"
	"slices"
	"testing"
	"time"
)

// MS-OXCROPS 2.2. A following request must survive even when the previous
// handle is invalid. The lengths here are independent of the decoders.
func TestMAPIAdditionalROPBoundaries(t *testing.T) {
	sizes := map[byte]int{
		0x11: 2, 0x1d: 9, 0x1e: 4, 0x1f: 8, 0x20: 16, 0x26: 9, 0x30: 8, 0x31: 3, 0x33: 5, 0x34: 16, 0x35: 12, 0x36: 13,
		0x39: 6, 0x3a: 9, 0x3b: 1, 0x40: 3, 0x42: 8, 0x45: 8, 0x46: 4, 0x47: 0, 0x48: 9, 0x4b: 5, 0x4c: 3, 0x50: 1, 0x51: 21, 0x52: 0,
		0x53: 3, 0x54: 2, 0x57: 4, 0x58: 2, 0x5b: 20, 0x5c: 20, 0x60: 16, 0x61: 24, 0x63: 31, 0x64: 47, 0x66: 4, 0x67: 5, 0x68: 0,
		0x6f: 2, 0x79: 4, 0x7a: 2, 0x86: 6, 0x91: 4, 0x92: 2,
	}
	if len(sizes) != 45 {
		t.Fatal("incomplete coverage")
	}
	for op, n := range sizes {
		t.Run(fmt.Sprintf("%02X", op), func(t *testing.T) {
			b := mapiROPBatch{indices: mapiWords(0, 1), user: &storage.User{ID: "test"}}
			b.handles = map[uint32]mapiObject{1: {kind: mapiLogonObject}}
			b.tree = &mapiFolderTree{}
			wire := append([]byte{op, 0, 0}, make([]byte, n)...)
			if op == 0x79 {
				wire[3] = 2
			}
			for j := 3; j < len(wire); j++ {
				short := mapiReader{data: wire[:j]}
				_, _ = b.operation(t.Context(), &short, time.Time{}, 100)
				if !short.bad {
					t.Fatalf("truncation at %d not detected", j)
				}
			}
			tail := []byte{0x7b, 0, 1}
			r := mapiReader{data: append(wire, tail...)}
			reply, status := b.operation(t.Context(), &r, time.Time{}, 100)
			if r.bad || status != 0 || len(reply) < 6 || !bytes.Equal(r.data, tail) {
				t.Fatalf("reply %x, status %x, remaining %x", reply, status, r.data)
			}
			out, status := b.operation(t.Context(), &r, time.Time{}, 100)
			if status != 0 || len(r.data) != 0 || !bytes.Equal(out, []byte{0x7b, 1, 0, 0, 0, 0, 0, 0, 0, 0}) {
				t.Fatalf("following ROP %x", out)
			}
		})
	}
}

func TestMAPITransferFragmentedProperties(t *testing.T) {
	f := mapiFolder{fid: 20, kind: kindMail}
	src := mapiObject{kind: mapiAssociatedObject, folder: 20, imported: &mapiImport{}, associated: &associatedEdit{values: map[uint32][]byte{}}}
	dst := src
	dst.imported = &mapiImport{}
	dst.associated = &associatedEdit{values: map[uint32][]byte{}}
	b := mapiROPBatch{indices: mapiWords(1, 2, mapiUnusedHandle), user: &storage.User{ID: "test"}}
	b.tree = &mapiFolderTree{folders: map[uint64]mapiFolder{20: f}}
	b.handles = map[uint32]mapiObject{1: src, 2: dst}
	b.nextHandle = 10
	call := func(wire []byte) []byte {
		t.Helper()
		r := mapiReader{data: wire}
		reply, status := b.operation(t.Context(), &r, time.Time{}, 65536)
		if status != 0 || r.bad || len(r.data) != 0 || len(reply) < 6 || binary.LittleEndian.Uint32(reply[2:]) != 0 {
			t.Fatalf("%x => %x / %x", wire, reply, status)
		}
		return reply
	}
	call([]byte{0x53, 0, 0, 2, 1, 0})
	const tag = 0x70010102
	body := mapiFastFragment{useCPID: true}
	body.property(tag, []byte{42, 24, 17})
	body.property(0x0037001f, mapiUnicode(nil, "Вид"))
	if !bytes.Contains(body.data, mapiWords(0x003784b0)) {
		t.Fatal("missing Unicode CPID")
	}
	body.emptyChildren(&mapiSyncContext{})
	for _, octet := range body.data {
		reply := call([]byte{0x54, 0, 2, 1, 0, octet})
		if len(reply) != 15 || binary.LittleEndian.Uint16(reply[13:]) != 1 {
			t.Fatalf("put buffer %x", reply)
		}
	}
	original := b.handles[1].associated.values
	if !bytes.Equal(original[tag], []byte{3, 0, 42, 24, 17}) || !bytes.Equal(original[0x0037001f], mapiUnicode(nil, "Вид")) {
		t.Fatalf("uploaded %x", original)
	}
	call(append([]byte{0x67, 0, 0, 1, 0, 0, 1, 0}, mapiWords(tag)...))
	if !bytes.Equal(b.handles[2].associated.values[tag], original[tag]) || len(b.handles[2].associated.values) != 1 {
		t.Fatal("CopyProperties did not respect inclusion list")
	}
	call(append([]byte{0x39, 0, 0, 1, 0, 0, 0, 1, 0}, mapiWords(tag)...))
	if !bytes.Equal(b.handles[2].associated.values[0x0037001f], original[0x0037001f]) {
		t.Fatal("CopyTo missed subject")
	}
	call(append([]byte{0x7a, 0, 1, 1, 0}, mapiWords(tag)...))
	if _, ok := b.handles[2].associated.values[tag]; ok {
		t.Fatal("DeletePropertiesNoReplicate failed")
	}
	call(append(append([]byte{0x79, 0, 1, 9, 0, 1, 0}, mapiWords(tag)...), 1, 0, 3))
	if !slices.Equal(b.handles[2].associated.values[tag], []byte{1, 0, 3}) {
		t.Fatal("SetPropertiesNoReplicate failed")
	}
}

func TestMAPISpoolerNotifications(t *testing.T) {
	server := mapiHTTP{sessions: map[string]*mapiSession{}}
	user := &storage.User{ID: "first", TenantID: "org"}
	for _, name := range []string{"a", "b", "other", "wrongFolder"} {
		s := &mapiSession{user: user.ID, tenant: user.TenantID, endpoint: mapiMailboxPath}
		reg := &mapiNotificationRegistration{mask: mapiNotifyNewMail | mapiNotifyCreated, previous: map[mapiNotificationKey]mapiNotificationObject{}}
		if name == "other" {
			s.user = "second"
		}
		if name == "wrongFolder" {
			reg.folder = 32
		}
		s.notifications.registrations = map[uint32]*mapiNotificationRegistration{1: reg}
		server.sessions[name] = s
	}
	event := mapiNotificationObject{key: mapiNotificationKey{folder: 42, message: 43}}
	server.announceMail(user, event)
	server.announceMail(user, event)
	for name, s := range server.sessions {
		events := s.notifications.pending
		if name == "other" || name == "wrongFolder" {
			if len(events) != 0 {
				t.Fatal("delivery crossed subscription boundary")
			}
			continue
		}
		if len(events) != 2 || events[0].flags != mapiNotifyCreated || events[1].flags != mapiNotifyNewMail {
			t.Fatalf("notifications for %s: %v", name, events)
		}
		if changes, _ := s.notifications.registrations[1].changes(1, map[mapiNotificationKey]mapiNotificationObject{event.key: event}, 16); len(changes) != 0 {
			t.Fatal("poll duplicated pushed event")
		}
	}
}

func TestMAPIOpenNestedMessage(t *testing.T) {
	file := messageAttachment{ContentType: "message/rfc822", Data: []byte("From: a@example.test\r\nSubject: nested\r\n\r\ninner")}
	b := mapiROPBatch{indices: mapiWords(1, mapiUnusedHandle), user: &storage.User{ID: "test"}}
	b.handles = map[uint32]mapiObject{1: {kind: mapiOutAttachmentObject, outAttachment: &mapiOutAttachment{file: file}}}
	b.nextHandle = 10
	for _, mode := range []byte{1, 2, 0} {
		r := mapiReader{data: []byte{0x46, 0, 0, 1, 0xff, 0xff, mode}}
		reply, status := b.operation(t.Context(), &r, time.Time{}, 65536)
		if status != 0 || r.bad || len(r.data) > 0 || len(reply) < 6 || reply[1] != 1 {
			t.Fatalf("bad open %x / %x", reply, status)
		}
		if mode != 0 {
			if binary.LittleEndian.Uint32(reply[2:]) != mapiAccessDenied || len(b.handles) != 1 {
				t.Fatalf("accepted nested edits %x", reply)
			}
			continue
		}
		h := binary.LittleEndian.Uint32(b.indices[4:])
		o := b.handles[h]
		if binary.LittleEndian.Uint32(reply[2:]) != 0 || !bytes.Contains(reply, mapiUnicode(nil, "nested")) || o.draft == nil || o.draft.subject != "nested" || b.draftWritable(h, o) {
			t.Fatalf("invalid nested message %x", reply)
		}
	}
}
