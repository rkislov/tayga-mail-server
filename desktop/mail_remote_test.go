package main

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
)

type imageTransport func(*http.Request) (*http.Response, error)

func (f imageTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRemoteConsentAndRetry(t *testing.T) {
	raw := `<img src="https://images.example.test/photo" alt="Лес"><img src="https://images.example.test/photo"><img src="https://images.example.test/two"><img src="http://images.example.test/insecure"><img src="https://images.example.test/pixel.gif"><img hidden src="https://images.example.test/hidden">`
	doc := prepareMail(message{HTML: raw})
	if !doc.remote || len(doc.images) > 0 || strings.Contains(doc.markup, "https://images") {
		t.Fatal("unapproved request")
	}
	data, _ := assets.ReadFile("assets/forest.jpg")
	var count atomic.Int32
	c := pictureClient()
	bad := true
	c.Transport = imageTransport(func(r *http.Request) (*http.Response, error) {
		count.Add(1)
		if r.Header.Get("Authorization")+r.Header.Get("Cookie")+r.Header.Get("Referer") != "" || r.URL.Scheme != "https" || r.URL.Path != "/photo" && r.URL.Path != "/two" {
			t.Error("unexpected subrequest")
		}
		code := 200
		if bad && r.URL.Path == "/two" {
			code = 404
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(bytes.NewReader(data)), Header: http.Header{}}, nil
	})
	first := loadPictures(t.Context(), doc.rawHTML, c)
	if len(first.photos) != 1 || count.Load() != 2 || !strings.Contains(first.problem, "404") {
		t.Fatal(first.problem, count.Load())
	}
	bad = false
	next := pictureBatch(t.Context(), doc.rawHTML, c, first, true)
	if len(next.photos) != 2 || count.Load() != 3 || next.problem != "" {
		t.Fatal(next.problem, count.Load())
	}
	html := mailHTML(raw, next.sources)
	if strings.Count(html, "<img ") != 3 || !strings.Contains(html, "img-src data:;") || strings.Contains(html, "https://images") {
		t.Fatal("expected data only")
	}
	if strings.Contains(prepareMail(message{HTML: raw}).markup, "<img ") {
		t.Fatal("permission reused")
	}
}

func TestRemoteBlockedDestinations(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "::1", "10.0.0.1", "169.254.169.254", "100.64.1.1", "fc00::1", "fe80::1", "0.1.2.3", "240.0.0.1"} {
		if publicPictureIP(netip.MustParseAddr(s)) {
			t.Error(s)
		}
	}
	c := pictureClient()
	c.Transport = imageTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "images.example.test" {
			t.Fatal("followed unsafe redirect")
		}
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://127.0.0.1/"}}, Body: http.NoBody}, nil
	})
	if _, _, err := fetchPicture(t.Context(), c, "https://images.example.test/redirect"); !strings.Contains(err, "302") {
		t.Fatal(err)
	}
}

func TestFolderOrderAndRefresh(t *testing.T) {
	f := folderIndex{Mailboxes: []mailbox{{ID: "team", Name: "Отдел (shared)", Owner: "team@example.test", Shared: true}, {ID: "sent", Role: "sent"}, {ID: "work", Name: "Проекты"}, {ID: "in", Role: "inbox"}}, Order: []string{"in", "work", "sent"}}
	if i := f.arrange("work"); i != 1 || f.Mailboxes[0].ID != "in" || f.Mailboxes[3].label() != "Отдел · team@example.test" {
		t.Fatal(f)
	}
	if i := f.arrange("deleted"); i != 0 {
		t.Fatal("lost fallback to inbox")
	}
}

func TestMailPictureBatches(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 12, 12))); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	var count atomic.Int32
	c := pictureClient()
	c.Transport = imageTransport(func(r *http.Request) (*http.Response, error) {
		count.Add(1)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data)), Header: http.Header{}}, nil
	})
	var html strings.Builder
	for i := range 28 {
		fmt.Fprintf(&html, `<img src="https://images.example.test/photo-%d">`, i)
	}
	raw := html.String()
	first := loadPictures(t.Context(), raw, c)
	if !first.more || first.problem != "" || len(first.photos) != 24 || count.Load() != 24 {
		t.Fatal(first.more, first.problem, len(first.photos), count.Load())
	}
	second := pictureBatch(t.Context(), raw, c, first, false)
	if second.more || second.problem != "" || len(second.photos) != 28 || count.Load() != 28 || len(first.sources) != 24 {
		t.Fatal(second.more, second.problem, len(second.photos), count.Load())
	}
	if strings.Count(mailHTML(raw, second.sources), "<img ") != 28 {
		t.Fatal("missing pictures")
	}
	for i := 28; i < 75; i++ {
		fmt.Fprintf(&html, `<img src="https://images.example.test/photo-%d">`, i)
	}
	third := pictureBatch(t.Context(), html.String(), c, second, false)
	fourth := pictureBatch(t.Context(), html.String(), c, third, false)
	if fourth.more || !fourth.linkLimit || len(fourth.photos) != pictureLimit || count.Load() != pictureLimit {
		t.Fatal("link limit", count.Load())
	}
	first.pixels = 12000000
	if !pictureBatch(t.Context(), raw, c, first, false).capped {
		t.Fatal("cumulative budget")
	}
}
