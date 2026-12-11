package flowsync

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/avatar"
	"github.com/tayga/tms/internal/storage"
)

func TestOutlookProfilePhoto(t *testing.T) {
	ctx, st, viewer, _, _, _ := syncFixture(t)
	h := &ewsHandler{store: st}
	newUser := func(domainID, email string) *storage.User {
		t.Helper()
		local, _, _ := strings.Cut(email, "@")
		user, err := st.CreateUser(ctx, &storage.User{DomainID: domainID, TenantID: viewer.TenantID, LocalPart: local, Email: email, AuthSource: "ldap", Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		return user
	}
	peer := newUser(viewer.DomainID, "profile@example.com")
	other, err := st.CreateDomain(ctx, viewer.TenantID, "other.example")
	if err != nil {
		t.Fatal(err)
	}
	hidden := newUser(other.ID, "profile@other.example")
	makeAvatar := func(target color.RGBA) avatar.Image {
		t.Helper()
		source := image.NewRGBA(image.Rect(0, 0, 2, 2))
		for y := range 2 {
			for x := range 2 {
				source.SetRGBA(x, y, target)
			}
		}
		var raw bytes.Buffer
		if err := png.Encode(&raw, source); err != nil {
			t.Fatal(err)
		}
		photo, err := avatar.Normalize(raw.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		return photo
	}
	directory := makeAvatar(color.RGBA{R: 220, A: 255})
	custom := makeAvatar(color.RGBA{B: 220, A: 255})
	for _, user := range []*storage.User{peer, hidden} {
		if err := avatar.SaveDirectory(ctx, st, user.ID, directory); err != nil {
			t.Fatal(err)
		}
	}
	get := func(email, validator string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/EWS/Exchange.asmx/s/GetUserPhoto?size=HR96x96&email="+email, nil)
		r.Header.Set("If-None-Match", validator)
		w := httptest.NewRecorder()
		h.serveUserPhoto(w, r.WithContext(withUser(ctx, viewer)))
		if w.Code != status {
			t.Fatalf("GetUserPhoto: got %d, want %d", w.Code, status)
		}
		return w
	}
	get(peer.Email, "", 404)
	if err := st.PutSetting(ctx, "domain.gal."+viewer.DomainID, "true"); err != nil {
		t.Fatal(err)
	}
	get(hidden.Email, "", 404)
	before := get(peer.Email, "", 200)
	if before.Header().Get("Content-Type") != "image/jpeg" || before.Header().Get("ETag") == "" {
		t.Fatal(before.Header())
	}
	get(peer.Email, before.Header().Get("ETag"), 304)
	if err := avatar.Save(ctx, st, peer.ID, custom); err != nil {
		t.Fatal(err)
	}
	after := get(peer.Email, before.Header().Get("ETag"), 200)
	if bytes.Equal(before.Body.Bytes(), after.Body.Bytes()) {
		t.Fatal("Tayga override did not replace the directory photo")
	}
	soap := func(body string) *protocolNode {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/EWS/Exchange.asmx", strings.NewReader(body))
		r := httptest.NewRecorder()
		h.ServeHTTP(r, req.WithContext(withUser(ctx, viewer)))
		doc, err := parseProtocolXML(r.Body.Bytes())
		if err != nil || r.Code != 200 {
			t.Fatalf("EWS: %d %v", r.Code, err)
		}
		return doc
	}
	assertJPEG := func(raw []byte) {
		t.Helper()
		if !bytes.Equal(raw, after.Body.Bytes()) {
			t.Fatal("Outlook protocol returned a different photo")
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(raw))
		if err != nil || cfg.Width != 96 || cfg.Height != 96 {
			t.Fatalf("expected a 96px JPEG: %v %v", cfg, err)
		}
	}
	photo := soap("<GetUserPhoto><Email>" + peer.Email + "</Email><SizeRequested>HR96x96</SizeRequested></GetUserPhoto>").find("GetUserPhotoResponse")
	if photo.value("ResponseCode") != "NoError" || photo.value("HasChanged") != "true" {
		t.Fatal(photo.render())
	}
	raw, err := base64.StdEncoding.DecodeString(photo.value("PictureData"))
	if err != nil {
		t.Fatal(err)
	}
	assertJPEG(raw)
	names := soap(`<ResolveNames ReturnFullContactData="true" ContactDataShape="AllProperties"><UnresolvedEntry>profile@example.com</UnresolvedEntry></ResolveNames>`)
	raw, err = base64.StdEncoding.DecodeString(names.find("Contact").value("Photo"))
	if err != nil {
		t.Fatal(err)
	}
	assertJPEG(raw)
	s := &mapiDirectorySession{}
	assertJPEG(nspiBinaryPayload(s.value(ctx, st, nspiEntry{user: peer}, nspiThumbnailPhoto, 1200, 0)))

	if err = avatar.Save(ctx, st, peer.ID, avatar.Image{}); err != nil {
		t.Fatal(err)
	}
	fallback := get(peer.Email, after.Header().Get("ETag"), 200)
	if !bytes.Equal(fallback.Body.Bytes(), before.Body.Bytes()) {
		t.Fatal("removing the Tayga override did not restore the directory photo")
	}
}
