package main

import (
	"image"
	"net/http"
	"net/http/httptest"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/test"
)

func TestPeerPhotosAPI(t *testing.T) {
	for _, id := range []string{"", "..", "u/../../x", "?token", "alex#x", "a%2fb"} {
		if chatPhotoPath(id) != "" {
			t.Error(id)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer sample" {
			t.Error("account header")
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/api/v4/users/abc/image":
		case "/api/v1/me/avatar":
			if r.URL.Query().Get("email") != "alex+work@desktop.test" {
				t.Error("address encoding")
			}
		default:
			http.NotFound(w, r)
			return
		}
		w.Write(asset("tayga.png").Content())
	}))
	defer srv.Close()
	c := newClient(t.Context(), nil, account{Origin: srv.URL, Tokens: tokens{Access: "sample"}})
	for _, path := range []string{directoryPhotoPath(" Alex+Work@desktop.test "), chatPhotoPath("abc")} {
		photo := c.fetchPhoto(c.ctx, path)
		if photo == nil || photo.Bounds().Dx() != 128 {
			t.Fatal(path)
		}
		if _, _, _, a := photo.At(0, 0).RGBA(); a != 0 {
			t.Error("expected round photo")
		}
	}
	if c.fetchPhoto(c.ctx, chatPhotoPath("missing")) != nil {
		t.Fatal("missing photo")
	}
}

func TestPeerPhotoRows(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	d := &desk{c: newClient(t.Context(), nil, account{})}
	d.resetPhotos()
	defer d.clearPhotos()
	first, second := chatPhotoPath("alpha"), chatPhotoPath("beta")
	p := d.photos
	p.pending[first] = nil
	p.pending[second] = nil
	r := newChatRow()
	d.fillChatRow(r, channel{Type: "D", Name: "alpha__me", Display: "Анна"}, "me")
	another := d.peerPhoto(first, "Анна", 28).(*fyne.Container)
	if len(p.pending[first]) != 2 {
		t.Fatal("expected shared request")
	}
	d.fillChatRow(r, channel{Type: "D", Name: "me__beta", Display: "Борис"}, "me")
	photo := image.NewRGBA(image.Rect(0, 0, 20, 20))
	p.finish(first, photo)
	if another.Objects[0].(*canvas.Image).Image != photo {
		t.Error("post portrait")
	}
	newBox := r.badge.Objects[0].(*fyne.Container)
	if _, ok := newBox.Objects[0].(*canvas.Image); ok {
		t.Fatal("photo leaked into reused row")
	}
	p.finish(second, photo)
	if newBox.Objects[0].(*canvas.Image).Image != photo {
		t.Error("row portrait")
	}
	d.clearPhotos()
	if p.ctx.Err() == nil || d.photos != nil {
		t.Error("cache retained")
	}
	d.c.offline = true
	d.resetPhotos()
	if d.photos != nil {
		t.Fatal("offline requests")
	}
}
