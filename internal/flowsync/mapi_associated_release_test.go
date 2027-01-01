// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func newFAIStreamFixture(t *testing.T, tag uint32, value []byte) *streamFixture {
	t.Helper()
	f := newStreamFixture(t)
	f.handles[1] = mapiObject{kind: mapiAssociatedObject, folder: 1, imported: &mapiImport{},
		associated: &associatedEdit{key: 7, values: map[uint32][]byte{tag: value}}}
	data, code := draftStreamData(f.handles[1], tag)
	if code != 0 {
		t.Fatal(code)
	}
	f.handles[2] = mapiObject{kind: mapiStreamObject, folder: 1, tag: tag,
		stream: &mapiDraftStream{parent: 1, data: data, writable: true}}
	return f
}

func TestMAPIReleaseFAIStreamClones(t *testing.T) {
	const tag = 0x7c070102
	old := mapiBinaryProperty([]byte("ab"))
	f := newFAIStreamFixture(t, tag, old)
	// Release the original while a clone is still being edited.
	out := f.call(t, []byte{ropWriteStream, 0, 0, 1, 0, 'X', ropCloneStream, 0, 0, 1, ropRelease, 0, 0}, 2, mapiUnusedHandle)
	streamStatus(t, out, ropWriteStream, 0)
	streamStatus(t, out[8:], ropCloneStream, 0)
	if len(out) != 14 || !bytes.Equal(f.handles[1].associated.property(tag), old) || f.handles[5].stream == nil {
		t.Fatalf("premature stream release: %x", out)
	}
	closeClone := []byte{ropWriteStream, 0, 0, 1, 0, 'Y', ropRelease, 0, 0}
	// A malformed trailing ROP must roll back both the edit and the release.
	if res := f.wire(append(bytes.Clone(closeClone), ropReadStream), 0x8008, 5); binary.LittleEndian.Uint32(res) != mapiBadROP {
		t.Fatalf("expected invalid batch: %x", res)
	}
	if !bytes.Equal(f.handles[1].associated.property(tag), old) || f.handles[5].stream == nil || string(f.handles[5].stream.data) != "Xb" {
		t.Fatal("failed batch changed the parent or clone")
	}
	streamStatus(t, f.call(t, closeClone, 5), ropWriteStream, 0)
	if !bytes.Equal(f.handles[1].associated.property(tag), mapiBinaryProperty([]byte("XY"))) || f.handles[5].stream != nil {
		t.Fatal("last clone did not stage the final value")
	}
}

func TestMAPIReleaseFAIStreamLockedTail(t *testing.T) {
	const tag = 0x7c070102
	old := mapiBinaryProperty([]byte("abc"))
	a, b := newFAIStreamFixture(t, tag, old), newFAIStreamFixture(t, tag, old)
	truncate := binary.LittleEndian.AppendUint64([]byte{ropSetStreamSize, 0, 0}, 1)
	streamStatus(t, a.call(t, truncate, 2), ropSetStreamSize, 0)
	streamStatus(t, b.call(t, streamRegionRequest(ropLockRegionStream, 2, 1, 1), 2), ropLockRegionStream, 0)
	if out := a.call(t, []byte{ropRelease, 0, 0}, 2); len(out) != 0 {
		t.Fatalf("Release has no ROP response: %x", out)
	}
	if !bytes.Equal(a.handles[1].associated.property(tag), old) || a.handles[2].stream != nil {
		t.Fatal("lock conflict changed the value or kept the stream open")
	}
	// The error belongs to this edit even across Execute boundaries.
	streamStatus(t, a.call(t, []byte{ropSaveChangesMessage, 0, 0, 0, 2}, 1), ropSaveChangesMessage, mapiAccessDenied)
}

func TestMAPIReleaseFAIStreamInvalidString(t *testing.T) {
	const tag = 0x7006001f
	old := mapiUnicode(nil, "old")
	f := newFAIStreamFixture(t, tag, old)
	truncate := binary.LittleEndian.AppendUint64([]byte{ropSetStreamSize, 0, 0}, 1)
	out := f.call(t, append(truncate, ropRelease, 0, 0, ropSaveChangesMessage, 0, 1, 1, 2), 2, 1)
	streamStatus(t, out, ropSetStreamSize, 0)
	streamStatus(t, out[6:], ropSaveChangesMessage, mapiBadROP)
	if len(out) != 12 || !bytes.Equal(f.handles[1].associated.property(tag), old) {
		t.Fatalf("invalid UTF-16 replaced the original: %x", out)
	}
}

func TestMAPIReleaseFAIStreamScope(t *testing.T) {
	const tag = 0x7c070102
	old := mapiBinaryProperty([]byte("abc"))
	writeAndRelease := []byte{ropWriteStream, 0, 0, 1, 0, 'X', ropRelease, 0, 0}
	// A normal row in a non-IPM folder uses the same Go object type as FAI.
	normal := newFAIStreamFixture(t, tag, old)
	normal.handles[1].associated.normal = true
	streamStatus(t, normal.call(t, writeAndRelease, 2), ropWriteStream, 0)
	if !bytes.Equal(normal.handles[1].associated.property(tag), old) {
		t.Fatal("implicit commit on a normal row")
	}
	draft := newStreamFixture(t)
	streamStatus(t, draft.call(t, writeAndRelease, 2), ropWriteStream, 0)
	if draft.handles[1].draft.html != "abcdef" {
		t.Fatal("implicit commit on an ordinary draft")
	}
	// A clean stream cannot overwrite a newer value set on the message.
	f := newFAIStreamFixture(t, tag, old)
	value := mapiBinaryProperty([]byte("new"))
	f.handles[1].associated.values[tag] = value
	f.call(t, []byte{ropRelease, 0, 0}, 2)
	if !bytes.Equal(f.handles[1].associated.property(tag), value) {
		t.Fatal("clean stream replaced a newer value")
	}
}
