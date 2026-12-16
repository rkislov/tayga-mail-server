package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
)

func TestSenderScope(t *testing.T) {
	m := message{From: "Отправитель <NEWS@Desktop.test>", Sender: "news@desktop.test", ReplyTo: "fake@desktop.test"}
	doc := mailDocument{m: m, remote: true}
	p := newSenderPermission(doc, "inbox")
	if p == nil || p.sender != "news@desktop.test" {
		t.Fatal(p)
	}
	prefs := imagePrefs{Mode: "always", Senders: []string{p.sender}}
	if !prefs.allows(p.sender) || prefs.allows("") || prefs.allows("news@desktop.test.fake") || prefs.allows(m.ReplyTo) {
		t.Fatal("sender scope")
	}
	for _, role := range []string{"junk", "spam", "trash"} {
		if newSenderPermission(doc, role) != nil {
			t.Fatal(role)
		}
	}
	for _, from := range []string{"news@desktop.test, other@desktop.test", "none", "news@desktop.test <other@desktop.test>", ""} {
		m.From = from
		if pictureSender(m) != "" {
			t.Fatal(from)
		}
	}
	doc.remote = false
	if newSenderPermission(doc, "inbox") != nil {
		t.Fatal("no remote pictures")
	}
}
func TestSenderPrefsFresh(t *testing.T) {
	var n atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != imagePrefsAPI || r.Method != "GET" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch n.Add(1) {
		case 1:
			fmt.Fprint(w, `{"mode":"block","senders":["a@example.org"]}`)
		case 2:
			fmt.Fprint(w, `{"mode":"block","senders":[]}`)
		case 3:
			fmt.Fprint(w, `{"mode":"bad","senders":["a@example.org"]}`)
		default:
			w.WriteHeader(503)
		}
	}))
	defer server.Close()
	c := newClient(t.Context(), testVault(t), account{Origin: server.URL})
	for i := range 4 {
		p, e := c.imagePrefs(t.Context())
		if (i >= 2) != (e != nil) || p.allows("a@example.org") != (i == 0) {
			t.Fatal(i, e, p)
		}
	}
	c.offline = true
	if e := c.setPictureSender("a@example.org", true); e == nil || n.Load() != 4 {
		t.Fatal("offline modification")
	}
}
func TestLocalPictureSenders(t *testing.T) {
	if os.Getenv("TAYGA_DESKTOP_PHONE_FIXTURE") != "1" {
		t.Skip("requires isolated fixture")
	}
	ctx := t.Context()
	login := func(email string) *client {
		c := newClient(ctx, testVault(t), account{Origin: "http://127.0.0.1:38962"})
		if _, e := c.login(email, "demo-local-only", "", ""); e != nil {
			t.Fatal(e)
		}
		return c
	}
	c := login("anna@desktop.test")
	peer := login("boris@desktop.test")
	addr := "photos@desktop.test"
	check := func(c *client, allowed bool) {
		p, e := c.imagePrefs(ctx)
		if e != nil || p.allows(addr) != allowed {
			t.Fatal(e, p)
		}
	}
	check(c, false)
	if e := c.setPictureSender(addr, true); e != nil {
		t.Fatal(e)
	}
	check(c, true)
	check(peer, false)
	if e := c.call("PUT", imagePrefsAPI, imagePrefs{"always", []string{addr, "other@desktop.test"}}, nil); e != nil {
		t.Fatal(e)
	}
	if e := c.setPictureSender(addr, false); e != nil {
		t.Fatal(e)
	}
	p, e := c.imagePrefs(ctx)
	if e != nil || p.Mode != "always" || p.allows(addr) || !p.allows("other@desktop.test") {
		t.Fatal(e, p)
	}
	if e = c.call("PUT", imagePrefsAPI, imagePrefs{"block", []string{}}, nil); e != nil {
		t.Fatal(e)
	}
	check(c, false)
}
