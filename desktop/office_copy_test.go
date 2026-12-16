package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestOfficeCopy(t *testing.T) {
	for _, bad := range []string{"", "*", "W/\"abc\"", "\"a\"\r\nX: x\"", "abc"} {
		if validOfficeTag(bad) {
			t.Fatal(bad)
		}
	}
	if !canEditCopy("отчёт.XLSX") || canEditCopy("тест.xlsm") || canEditCopy("тест.exe") {
		t.Fatal("unexpected file type")
	}
	v := testVault(t)
	for _, mode := range []string{"save", "conflict", "locked", "verify", "no-tag", "reopen", "stale"} {
		t.Run(mode, func(t *testing.T) {
			file, tag, puts := "old", `"v1"`, 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer test" || r.URL.Query().Get("path") != "Папка/План.xlsx" {
					t.Error("wrong account or path")
					w.WriteHeader(403)
					return
				}
				if r.Method == "PUT" {
					if r.Header.Get("If-Match") != `"v1"` || r.Header.Get("If-None-Match") != "" {
						t.Error("unguarded write")
					}
					puts++
					if mode == "locked" {
						w.WriteHeader(423)
						return
					}
					if mode == "conflict" {
						w.WriteHeader(409)
						return
					}
					data, _ := io.ReadAll(r.Body)
					file, tag = string(data), `"v2"`
					if mode == "verify" {
						file = "unexpected"
					}
					w.WriteHeader(200)
					return
				}
				if mode != "no-tag" {
					w.Header().Set("ETag", tag)
				}
				fmt.Fprint(w, file)
			}))
			defer srv.Close()
			a := account{Origin: srv.URL, ID: "user", Tokens: tokens{Access: "test"}}
			c := newClient(t.Context(), v, a)
			name := "Папка/План.xlsx"
			target := filePlace{}.endpoint("/content", name)
			cp, err := c.beginCopy(target, name)
			if mode == "no-tag" {
				if err == nil {
					t.Fatal("accepted missing version")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			filename := c.editPath(cp, name)
			if b, e := os.ReadFile(filename); e != nil || string(b) != "old" {
				t.Fatal(e)
			}
			if c.finishCopy(target, name, cp, false) == nil {
				t.Fatal("sent unchanged copy")
			}
			if err = os.WriteFile(filename, []byte("new"), 0600); err != nil {
				t.Fatal(err)
			}
			other := newClient(t.Context(), v, account{Origin: srv.URL, ID: "other"})
			if x, _ := other.pendingCopy(target); x.Directory != "" {
				t.Fatal("cross-account edit")
			}
			if mode == "reopen" {
				c = newClient(t.Context(), v, a)
				if x, e := c.beginCopy(target, name); e != nil || x != cp {
					t.Fatal("lost edit", e)
				}
			}
			if mode == "stale" {
				file = "concurrent change"
			}
			err = c.finishCopy(target, name, cp, false)
			if mode == "save" || mode == "reopen" {
				if err != nil || file != "new" || puts != 1 {
					t.Fatal(err, puts)
				}
				if _, e := os.Stat(filename); !os.IsNotExist(e) {
					t.Fatal("copy still present")
				}
				if x, e := c.pendingCopy(target); e != nil || x.Directory != "" {
					t.Fatal("pending after save")
				}
				return
			}
			if err == nil || mode == "stale" && puts != 0 {
				t.Fatal("unconfirmed save", mode)
			}
			if b, e := os.ReadFile(filename); e != nil || string(b) != "new" {
				t.Fatal("lost changes")
			}
			if err = c.finishCopy(target, name, cp, true); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLocalOfficeCopy(t *testing.T) {
	if os.Getenv("TAYGA_DESKTOP_MAIL_FIXTURE") != "1" {
		t.Skip("requires isolated fixture")
	}
	c := newClient(t.Context(), testVault(t), account{Origin: "http://127.0.0.1:38962"})
	if _, e := c.login("anna@desktop.test", "demo-local-only", "", ""); e != nil {
		t.Fatal(e)
	}
	if _, e := c.verify(); e != nil {
		t.Fatal(e)
	}
	for _, ext := range []string{".xlsx", ".docx", ".pptx"} {
		name := "Тест " + uuid.NewString() + ext
		target := filePlace{}.endpoint("/content", name)
		if e := c.call("PUT", target, fileUpload("initial"), nil); e != nil {
			t.Fatal(e)
		}
		copy, e := c.beginCopy(target, name)
		if e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(c.editPath(copy, name), []byte("edited"+ext), 0600); e != nil {
			t.Fatal(e)
		}
		if e = c.finishCopy(target, name, copy, false); e != nil {
			t.Fatal(e)
		}
		if _, e = c.authorized("PUT", target, &officeTransfer{data: []byte("stale"), match: copy.Tag}); e != statusError(409) {
			t.Fatal("stale write", e)
		}
		data, e := c.authorized("GET", target, nil)
		if e != nil || !strings.EqualFold(string(data), "edited"+ext) {
			t.Fatal(e)
		}
	}
}
