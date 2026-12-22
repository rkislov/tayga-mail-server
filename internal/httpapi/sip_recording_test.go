package httpapi

import (
	"bytes"
	"encoding/binary"
	"net/http"
	"testing"

	"github.com/tayga/tms/internal/storage"
)

func TestSIPRecordingRange(t *testing.T) {
	f := newFileFixture(t)
	ctx := t.Context()
	u, err := f.s.store.GetUserByID(ctx, f.users[0])
	if err != nil {
		t.Fatal(err)
	}
	if err = f.s.store.UpdateUserRoles(ctx, u.ID, storage.RoleTenantAdmin); err != nil {
		t.Fatal(err)
	}
	m := storage.SIPMedia{TenantID: u.TenantID, ID: storage.NewID(), Kind: "recording", Caller: "101", Recipient: "102", Seconds: 6}
	header := make([]byte, 44)
	copy(header, "RIFF")
	for i, chunk := range [][]byte{bytes.Repeat([]byte{22}, storage.RecordingBlock), {11, 12, 13, 14}} {
		binary.LittleEndian.PutUint32(header[40:], uint32(storage.RecordingBlock*i+len(chunk)))
		if err = f.s.store.AppendSIPRecording(ctx, m, i, header, chunk); err != nil {
			t.Fatal(err)
		}
	}
	base := "/api/v1/admin/tenants/" + u.TenantID + "/sip/media/"
	f.call(-1, http.MethodGet, base+m.ID, "", http.StatusUnauthorized)
	f.call(1, http.MethodGet, base+m.ID, "", http.StatusForbidden)
	w := f.call(0, http.MethodGet, base+m.ID, "", http.StatusPartialContent, "Range", "bytes=-6")
	if !bytes.Equal(w.Body.Bytes(), []byte{22, 22, 11, 12, 13, 14}) || w.Header().Get("Content-Range") != "bytes 320042-320047/320048" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("wrong cross-block range or caching")
	}
	f.call(0, http.MethodGet, base+m.ID, "", http.StatusRequestedRangeNotSatisfiable, "Range", "bytes=320048-")
	m.ID = storage.NewID()
	old := []byte("RIFF legacy recording")
	if err = f.s.store.SaveSIPMedia(ctx, m, old); err != nil {
		t.Fatal(err)
	}
	legacy := f.call(0, http.MethodGet, base+m.ID, "", http.StatusOK)
	if !bytes.Equal(legacy.Body.Bytes(), old) {
		t.Fatal("legacy recording changed")
	}
}
