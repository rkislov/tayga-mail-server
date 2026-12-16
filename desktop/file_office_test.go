package main

import (
	"github.com/google/uuid"
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestOfficeURLs(t *testing.T) {
	const base = "https://mail.desktop.test"
	for _, tc := range []struct {
		place  filePlace
		prefix string
	}{{filePlace{}, "/dav/files/"}, {filePlace{owner: "peer", root: "Проект"}, "/dav/shared/peer@desktop.test/"}, {filePlace{owner: "space"}, "/dav/spaces/space/"}} {
		for ext, scheme := range map[string]string{"DOCX": "ms-word", "xlsx": "ms-excel", "pptx": "ms-powerpoint"} {
			name := "Проект/Файл #1 + 100%." + ext
			dav, err := davURL(base, tc.place, name, "peer@desktop.test")
			if err != nil {
				t.Fatal(err)
			}
			u, err := url.Parse(dav)
			if err != nil || u.Path != tc.prefix+name || u.Fragment != "" || u.RawQuery != "" || u.User != nil {
				t.Fatal(dav)
			}
			app := editorFor(name)
			if app.uri(dav, true).String() != scheme+":ofe|u|"+dav || app.uri(dav, false).String() != scheme+":ofv|u|"+dav {
				t.Fatal("Office URI")
			}
		}
	}
	for _, raw := range []string{"http://example.test", "https://me:secret@example.test", "https://example.test?a=b"} {
		if _, e := davURL(raw, filePlace{}, "test.xlsx", ""); e == nil {
			t.Fatal("unsafe origin")
		}
	}
	if _, e := davURL(base, filePlace{}, "../test.docx", ""); e == nil {
		t.Fatal("unsafe path")
	}
	if _, e := davURL(base, filePlace{owner: "peer", root: "folder"}, "other/test.docx", "peer@desktop.test"); e == nil {
		t.Fatal("wrong share")
	}
}
func TestLocalOfficeDAV(t *testing.T) {
	if os.Getenv("TAYGA_DESKTOP_MAIL_FIXTURE") != "1" {
		t.Skip("requires isolated fixture")
	}
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	login := func(name string) *client {
		c := newClient(t.Context(), testVault(t), account{Origin: "http://127.0.0.1:38962"})
		_, e := c.login(name+"@desktop.test", "demo-local-only", "", "")
		check(e)
		_, e = c.verify()
		check(e)
		return c
	}
	c, peer := login("anna"), login("boris")
	name := "План #1 + 100% " + uuid.NewString() + ".docx"
	place := filePlace{}
	content := place.endpoint("/content", name)
	check(c.call("PUT", content, fileUpload("original"), nil))
	check(c.call("POST", filesAPI+"/access", map[string]string{"path": name, "email": peer.Email, "rights": "write"}, nil))
	f := filePlace{root: name, owner: c.ID, rights: "write"}
	owner, e := peer.sharedOwner(f, name)
	check(e)
	if owner != c.Email {
		t.Fatal("wrong owner")
	}
	link, e := davURL("https://desktop.test", f, name, owner)
	check(e)
	dav := strings.TrimPrefix(link, "https://desktop.test")
	data, e := peer.authorized("GET", dav, nil)
	check(e)
	if string(data) != "original" {
		t.Fatal("wrong webdav contents")
	}
	_, e = peer.exchange(peer.ctx, "PUT", dav, []byte("updated"), peer.Tokens.Access)
	check(e)
	data, e = c.authorized("GET", content, nil)
	check(e)
	if string(data) != "updated" {
		t.Fatal("saved changes not visible in files")
	}
}
