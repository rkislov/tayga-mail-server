// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"context"
	"encoding/binary"
	"sync"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

// Exercise the actual Execute boundary, including handle snapshots and reply limits.
type streamFixture struct {
	mapiMailboxSession
	user storage.User
	now  time.Time
}

func newStreamFixture(t *testing.T) *streamFixture {
	f := &streamFixture{user: storage.User{TenantID: "stream-test", ID: t.Name()}, now: time.Unix(100, 0)}
	f.tree = &mapiFolderTree{folders: map[uint64]mapiFolder{1: {fid: 1, mailbox: "drafts"}}}
	f.handles = map[uint32]mapiObject{}
	for i, text := range []string{"abcdef", "123456"} {
		h := uint32(1 + i*2)
		f.handles[h] = mapiObject{kind: mapiDraftObject, folder: 1, draft: &mapiDraft{id: text, html: text}}
		f.handles[h+1] = mapiObject{kind: mapiStreamObject, folder: 1, tag: 0x10130102, stream: &mapiDraftStream{parent: h, data: []byte(text), writable: true}}
	}
	f.nextHandle = 4
	t.Cleanup(f.releaseStreamLocks)
	return f
}
func (f *streamFixture) wire(ops []byte, limit uint32, handles ...uint32) []byte {
	request := binary.LittleEndian.AppendUint16(nil, uint16(len(ops)+2))
	request = append(request, ops...)
	request = append(request, mapiWords(handles...)...)
	return f.execute(context.Background(), nil, nil, nil, &f.user, mapiPackRPC(request), limit, f.now, nil)
}
func (f *streamFixture) call(t *testing.T, ops []byte, handles ...uint32) []byte {
	t.Helper()
	wire := f.wire(ops, 0x8008, handles...)
	if len(wire) < 20 || binary.LittleEndian.Uint32(wire) != 0 {
		t.Fatalf("Execute %x: %x", ops, wire)
	}
	payload, ok := mapiUnpackRPC(wire[16 : len(wire)-4])
	if !ok || len(payload) < 2 || int(binary.LittleEndian.Uint16(payload)) != len(payload)-4*len(handles) {
		t.Fatalf("bad stream response: %x", wire)
	}
	return payload[2 : len(payload)-4*len(handles)]
}
func streamStatus(t *testing.T, reply []byte, op byte, code uint32) {
	t.Helper()
	if len(reply) < 6 || reply[0] != op || binary.LittleEndian.Uint32(reply[2:]) != code {
		t.Fatalf("want ROP %02x status %08x, got %x", op, code, reply)
	}
}
func streamRegionRequest(op byte, offset, size uint64, flags uint32) []byte {
	buf := binary.LittleEndian.AppendUint64([]byte{op, 0, 0}, offset)
	buf = binary.LittleEndian.AppendUint64(buf, size)
	return binary.LittleEndian.AppendUint32(buf, flags)
}

func TestMAPIStreamCloneCopy(t *testing.T) {
	f := newStreamFixture(t)
	seek := binary.LittleEndian.AppendUint64([]byte{0x2e, 0, 0, 0}, 1)
	out := f.call(t, append(seek, 0x3b, 0, 0, 1), 2, mapiUnusedHandle)
	if !bytes.Equal(out[14:], []byte{0x3b, 1, 0, 0, 0, 0}) || f.handles[5].position != 1 {
		t.Fatalf("clone %x", out)
	}
	seek = binary.LittleEndian.AppendUint64([]byte{0x2e, 0, 1, 0}, 2)
	op := binary.LittleEndian.AppendUint64([]byte{0x3a, 0, 0, 1}, ^uint64(0))
	out = f.call(t, append(seek, op...), 2, 5)
	want := append([]byte{0x3a, 0, 0, 0, 0, 0}, mapiWords(5, 0, 5, 0)...)
	if !bytes.Equal(out[14:], want) {
		t.Fatalf("copy counts %x", out)
	}
	a, b := f.handles[2], f.handles[5]
	if a.position != 6 || b.position != 7 || a.stream != b.stream || string(a.stream.data) != "abbcdef" {
		t.Fatalf("overlapping copy: %d %d %q", a.position, b.position, a.stream.data)
	}
	out = f.call(t, op, 2, 5)
	if !bytes.Equal(out[6:], mapiWords(1, 0, 1, 0)) {
		t.Fatalf("short copy %x", out)
	}
	resize := binary.LittleEndian.AppendUint64([]byte{0x2f, 0, 0}, 2)
	out = f.call(t, append(resize, 0x2c, 0, 1, 1, 0), 2, 5)
	if !bytes.Equal(out[6:], []byte{0x2c, 1, 0, 0, 0, 0, 0, 0}) || f.handles[5].position != 8 {
		t.Fatalf("truncation changed the other cursor: %x", out)
	}
	f.call(t, []byte{0x2d, 0, 1, 1, 0, 'x', 0x5d, 0, 0}, 2, 5)
	if f.handles[1].draft.html != "ab\x00\x00\x00\x00\x00\x00x" || f.handles[5].stream.dirty {
		t.Fatal("sparse clone write or commit lost")
	}
}

func TestMAPIStreamCopyFailure(t *testing.T) {
	f := newStreamFixture(t)
	op := binary.LittleEndian.AppendUint64([]byte{0x3a, 0, 0, 1}, 3)
	out := f.call(t, op, 2, mapiUnusedHandle)
	want := append([]byte{0x3a, 0, 3, 5, 0, 0}, mapiWords(1, 0, 0, 0, 0)...)
	if !bytes.Equal(out, want) {
		t.Fatalf("null destination %x", out)
	}
	for _, test := range []struct{ source, dest, code uint32 }{{1, 4, mapiInvalidObject}, {2, 2, mapiInvalidParameter}, {2, 3, mapiInvalidObject}} {
		out = f.call(t, op, test.source, test.dest)
		streamStatus(t, out, 0x3a, test.code)
		if !bytes.Equal(out[6:], make([]byte, 16)) {
			t.Fatalf("failure counts %x", out)
		}
	}
	f.handles[4].stream.writable = false
	streamStatus(t, f.call(t, op, 2, 4), 0x3a, mapiAccessDenied)
	f.handles[4].stream.writable = true
	for _, req := range []struct {
		ops         []byte
		limit, code uint32
	}{
		{append(bytes.Clone(op), 0x2e), 0x8008, mapiBadROP},
		{op, 39, mapiBufferSmall},
	} {
		wire := f.wire(req.ops, req.limit, 2, 4)
		if binary.LittleEndian.Uint32(wire) != req.code {
			t.Fatalf("Execute error %x", wire)
		}
	}
	if f.handles[2].position != 0 || f.handles[4].position != 0 || string(f.handles[4].stream.data) != "123456" {
		t.Fatal("failed copy changed state")
	}
}

func TestMAPIStreamRegionAccess(t *testing.T) {
	a, b := newStreamFixture(t), newStreamFixture(t)
	lock := streamRegionRequest(0x5b, 1, 2, 1)
	unlock := streamRegionRequest(0x5c, 1, 2, 1)
	read := []byte{0x2c, 0, 0, 3, 0}
	write := []byte{0x2d, 0, 0, 2, 0, 'x', 'y'}
	copyOp := binary.LittleEndian.AppendUint64([]byte{0x3a, 0, 0, 1}, 2)
	streamStatus(t, a.call(t, lock, 2), 0x5b, 0)
	streamStatus(t, b.call(t, unlock, 2), 0x5c, 0)
	streamStatus(t, b.call(t, write, 2), 0x2d, mapiAccessDenied)
	streamStatus(t, b.call(t, copyOp, 4, 2), 0x3a, mapiAccessDenied)
	if b.handles[4].position != 0 || b.handles[2].position != 0 {
		t.Fatal("locked copy moved cursors")
	}
	if out := b.call(t, read, 2); string(out[8:]) != "abc" {
		t.Fatalf("write-only lock blocked reader: %x", out)
	}
	streamStatus(t, b.call(t, write, 2), 0x2d, 0) // right edge is outside [1,3)
	streamStatus(t, b.call(t, []byte{0x5d, 0, 0}, 2), 0x5d, mapiAccessDenied)
	streamStatus(t, a.call(t, streamRegionRequest(0x5c, 1, 2, 2), 2), 0x5c, 0)
	streamStatus(t, b.call(t, lock, 2), 0x5b, mapiAccessDenied)
	// An unlock by a clone belongs to the same session.
	a.call(t, []byte{0x3b, 0, 0, 1}, 2, mapiUnusedHandle)
	streamStatus(t, a.call(t, unlock, 5), 0x5c, 0)
	streamStatus(t, b.call(t, streamRegionRequest(0x5b, 0, 3, 0), 2), 0x5b, 0)
	out := a.call(t, read, 2)
	if len(out) != 8 || binary.LittleEndian.Uint16(out[6:]) != 0 {
		t.Fatalf("read count on lock failure %x", out)
	}
	streamStatus(t, out, 0x2c, mapiAccessDenied)
	streamStatus(t, a.call(t, copyOp, 2, 4), 0x3a, mapiAccessDenied)
	b.call(t, []byte{0x01, 0, 0}, 2)
	streamStatus(t, a.call(t, lock, 2), 0x5b, 0)
	for _, req := range [][]byte{streamRegionRequest(0x5b, 0, 0, 1), streamRegionRequest(0x5c, ^uint64(0), 2, 0)} {
		streamStatus(t, a.call(t, req, 2), req[0], mapiInvalidParameter)
	}
}

func TestMAPIStreamRegionExpiry(t *testing.T) {
	a, b, c := newStreamFixture(t), newStreamFixture(t), newStreamFixture(t)
	lock := streamRegionRequest(0x5b, 0, 2, 2)
	read := []byte{0x2c, 0, 0, 1, 0}
	streamStatus(t, a.call(t, lock, 2), 0x5b, 0)
	streamStatus(t, a.call(t, lock, 4), 0x5b, 0)
	a.call(t, []byte{0x3b, 0, 0, 1, 0x2d, 0, 1, 1, 0, 'z'}, 2, mapiUnusedHandle)
	b.now = a.now.Add(30 * time.Second)
	streamStatus(t, b.call(t, lock, 2), 0x5b, mapiAccessDenied)
	b.now = b.now.Add(time.Nanosecond)
	bad := append(bytes.Clone(lock), 0x2c)
	if wire := b.wire(bad, 0x8008, 2); binary.LittleEndian.Uint32(wire) != mapiBadROP {
		t.Fatalf("invalid batch %x", wire)
	}
	if len(a.locks.expired) != 0 || a.locks.revoking != 0 || !a.handles[2].stream.dirty {
		t.Fatal("rollback expired the original owner")
	}
	streamStatus(t, b.call(t, lock, 2), 0x5b, 0)
	a.now = b.now
	streamStatus(t, a.call(t, read, 2), 0x2c, mapiNetworkError)
	if a.handles[2].stream != a.handles[5].stream || a.handles[2].stream.dirty || string(a.handles[2].stream.data) != "abcdef" {
		t.Fatal("pending bytes survived expiration")
	}
	streamStatus(t, a.call(t, []byte{0x5d, 0, 0}, 5), 0x5d, mapiNetworkError)
	streamStatus(t, a.call(t, read, 4), 0x2c, 0)
	c.now = b.now
	streamStatus(t, c.call(t, lock, 4), 0x5b, mapiAccessDenied)
	b.releaseStreamLocks()
	streamStatus(t, c.call(t, lock, 2), 0x5b, 0)
}

func TestMAPIStreamRegionConcurrent(t *testing.T) {
	const workers = 12
	lock := streamRegionRequest(0x5b, 1, 2, 2)
	start := make(chan struct{})
	replies := make(chan []byte, workers)
	var wg sync.WaitGroup
	for range workers {
		f := newStreamFixture(t)
		wg.Go(func() { <-start; replies <- f.wire(lock, 0x8008, 2) })
	}
	close(start)
	wg.Wait()
	close(replies)
	wins := 0
	for wire := range replies {
		payload, ok := mapiUnpackRPC(wire[16 : len(wire)-4])
		if !ok || len(payload) != 12 {
			t.Fatalf("bad reply %x", wire)
		}
		switch binary.LittleEndian.Uint32(payload[4:]) {
		case 0:
			wins++
		case mapiAccessDenied:
		default:
			t.Fatalf("unexpected lock reply %x", payload)
		}
	}
	if wins != 1 {
		t.Fatalf("granted %d conflicting locks", wins)
	}
}

func TestMAPIStreamLostExtensionAndTruncation(t *testing.T) {
	a, b := newStreamFixture(t), newStreamFixture(t)
	lock := streamRegionRequest(0x5b, 6, 2, 2)
	streamStatus(t, a.call(t, lock, 2), 0x5b, 0)
	seek := binary.LittleEndian.AppendUint64([]byte{0x2e, 0, 0, 0}, 6)
	a.call(t, append(seek, 0x3b, 0, 0, 1, 0x2d, 0, 1, 2, 0, 'X', 'Y'), 2, mapiUnusedHandle)
	b.now = a.now.Add(31 * time.Second)
	streamStatus(t, b.call(t, lock, 2), 0x5b, 0)
	a.now = b.now
	streamStatus(t, a.call(t, []byte{0x2c, 0, 0, 2, 0}, 2), 0x2c, mapiNetworkError)
	if len(a.handles[2].stream.data) != 6 {
		t.Fatal("expired extension retained")
	}
	resize := binary.LittleEndian.AppendUint64([]byte{0x2f, 0, 0}, 1)
	streamStatus(t, a.call(t, resize, 4), 0x2f, 0)
	streamStatus(t, b.call(t, streamRegionRequest(0x5b, 3, 1, 1), 4), 0x5b, 0)
	streamStatus(t, a.call(t, []byte{0x5d, 0, 0}, 4), 0x5d, mapiAccessDenied)
	if a.handles[3].draft.html != "123456" {
		t.Fatal("locked trailing bytes were removed by commit")
	}
}
