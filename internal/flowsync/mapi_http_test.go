// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.

package flowsync_test

import (
	"bytes"
	"encoding/binary"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/flowsync"
	"github.com/tayga/tms/internal/storage"
)

func TestFlowSyncMAPIHTTP(t *testing.T) {
	ctx := t.Context()
	store, err := storage.Open(ctx, config.StorageConfig{
		Driver: "sqlite",
		SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "mapi.db")},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	layer := auth.NewLayer(store, config.LDAPConfig{}, config.MFAConfig{}, config.OIDCConfig{})
	hash, err := layer.Hasher.Hash("test-password")
	if err != nil {
		t.Fatal(err)
	}
	makeUser := func(local, host string) *storage.User {
		t.Helper()
		tenant, err := store.CreateTenant(ctx, host)
		if err != nil {
			t.Fatal(err)
		}
		domain, err := store.CreateDomain(ctx, tenant.ID, host)
		if err != nil {
			t.Fatal(err)
		}
		user, err := store.CreateUser(ctx, &storage.User{
			TenantID: tenant.ID, DomainID: domain.ID, Email: local + "@" + host, LocalPart: local,
			DisplayName: "Роман", AuthSource: "local", PasswordHash: hash, Enabled: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return user
	}
	owner := makeUser("one", "example.test")
	other := makeUser("two", "other.test")

	cfg := &config.Config{
		Server:   config.ServerConfig{Hostname: "mail.example.test"},
		HTTP:     config.HTTPConfig{PublicURL: "https://mail.example.test"},
		FlowSync: config.FlowSyncConfig{Enabled: true},
	}
	mux := http.NewServeMux()
	flowsync.Mount(mux, cfg, slog.Default(), store, layer, nil)
	disabled := httptest.NewRecorder()
	mux.ServeHTTP(disabled, httptest.NewRequest(http.MethodPost, "https://mail.example.test/mapi/emsmdb", nil))
	if disabled.Code != http.StatusNotFound {
		t.Fatalf("disabled endpoint returned %d", disabled.Code)
	}
	cfg.FlowSync.MAPIHTTPExperimental = true
	mux = http.NewServeMux()
	flowsync.Mount(mux, cfg, slog.Default(), store, layer, nil)
	server := httptest.NewTLSServer(mux)
	t.Cleanup(server.Close)

	const mailbox = "/mapi/emsmdb"
	const addressBook = "/mapi/nspi"
	const contentType = "application/mapi-http"

	plain := httptest.NewRecorder()
	mux.ServeHTTP(plain, httptest.NewRequest(http.MethodPost, mailbox, nil))
	if plain.Code != http.StatusNotFound {
		t.Fatalf("plaintext endpoint returned %d", plain.Code)
	}
	autodiscover := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/Autodiscover/Autodiscover.xml", strings.NewReader(
		"<Autodiscover><Request><EMailAddress>"+owner.Email+"</EMailAddress></Request></Autodiscover>"))
	req.Header.Set("X-MapiHttpCapability", "1")
	mux.ServeHTTP(autodiscover, req)
	if xml := autodiscover.Body.String(); !strings.Contains(xml, "/EWS/Exchange.asmx") || strings.Contains(xml, "mapiHttp") {
		t.Fatalf("unexpected Autodiscover XML %s", xml)
	}

	call := func(path, requestType, email string, body []byte, cookies ...*http.Cookie) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if email != "" {
			req.SetBasicAuth(email, "test-password")
		}
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("X-RequestType", requestType)
		req.Header.Set("X-RequestId", "{00000000-0000-0000-0000-000000000001}:1")
		req.Header.Set("X-ClientInfo", "client-test")
		for _, cookie := range cookies {
			req.AddCookie(cookie)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode == http.StatusOK {
			responseType := contentType
			if resp.Header.Get("X-ResponseCode") != "0" {
				responseType = "text/html; charset=utf-8"
			}
			meta, binaryBody, ok := bytes.Cut(data, []byte("\r\n\r\n"))
			if !ok || !bytes.HasPrefix(meta, []byte("PROCESSING\r\nDONE\r\n")) ||
				resp.Header.Get("Content-Type") != responseType || resp.Header.Get("X-RequestId") != req.Header.Get("X-RequestId") ||
				resp.Header.Get("X-RequestType") != requestType || resp.Header.Get("X-ClientInfo") != "client-test" {
				t.Fatalf("%s: invalid response headers %v or metadata %q", requestType, resp.Header, meta)
			}
			data = binaryBody
		}
		return resp, data
	}
	expect := func(resp *http.Response, code string) {
		t.Helper()
		if got := resp.Header.Get("X-ResponseCode"); resp.StatusCode != http.StatusOK || got != code {
			t.Fatalf("HTTP %d, MAPI code %q, want %q", resp.StatusCode, got, code)
		}
	}
	contextCookies := func(resp *http.Response, path string) []*http.Cookie {
		t.Helper()
		cookies := resp.Cookies()
		if len(cookies) != 2 || cookies[0].Name != "MapiContext" || cookies[1].Name != "MapiSequence" {
			t.Fatalf("expected context and sequence cookies, got %d cookies", len(cookies))
		}
		for _, cookie := range cookies {
			if cookie.Path != path || !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
				t.Fatalf("invalid cookie attributes for %q", cookie.Name)
			}
		}
		return cookies
	}
	connect := func(name string) []byte {
		data := append([]byte(name), 0)
		for _, value := range []uint32{0, 1252, 1033, 1033, 0} {
			data = binary.LittleEndian.AppendUint32(data, value)
		}
		return data
	}

	resp, _ := call(mailbox, "Connect", "", connect(owner.Email))
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") == "" {
		t.Fatalf("anonymous connect returned HTTP %d", resp.StatusCode)
	}
	resp, _ = call(mailbox, "Connect", owner.Email, connect(other.Email))
	expect(resp, "11")
	resp, _ = call(mailbox+"?MailboxId="+url.QueryEscape(other.Email), "Connect", owner.Email, connect(owner.Email))
	expect(resp, "11")
	resp, _ = call(mailbox, "PING", owner.Email, nil)
	expect(resp, "13")

	resp, data := call(mailbox, "Connect", owner.Email, connect(owner.Email))
	expect(resp, "0")
	cookies := contextCookies(resp, mailbox)
	if len(data) < 20 || binary.LittleEndian.Uint32(data) != 0 ||
		!bytes.Contains(data, []byte("/o=Tayga/ou=FlowSync/cn=Recipients/cn=\x00")) ||
		!bytes.Contains(data, []byte{0x20, 0x04, 0x3e, 0x04, 0x3c, 0x04, 0x30, 0x04, 0x3d, 0x04, 0, 0}) {
		t.Fatalf("invalid Connect response body: %x", data)
	}

	resp, data = call(mailbox, "PING", owner.Email, nil, cookies[0])
	expect(resp, "0")
	if len(data) != 0 || resp.Header.Get("X-ExpirationInfo") != "900000" || len(resp.Cookies()) != 0 {
		t.Fatalf("invalid PING response")
	}
	resp, _ = call(mailbox, "PING", owner.Email, []byte{1}, cookies...)
	expect(resp, "12")
	resp, _ = call(mailbox, "PING", other.Email, nil, cookies...)
	expect(resp, "11")
	resp, _ = call(addressBook, "PING", owner.Email, nil, cookies...)
	expect(resp, "11")
	resp, _ = call(mailbox, "Execute", owner.Email, make([]byte, 17), cookies...)
	expect(resp, "12")
	resp, _ = call(mailbox, "Execute", owner.Email, make([]byte, 256<<10+1), cookies...)
	expect(resp, "9")
	resp, data = call(mailbox, "Execute", owner.Email, make([]byte, 16), cookies...)
	expect(resp, "0")
	rotated := resp.Cookies()
	if !bytes.Equal(data, make([]byte, 20)) || len(rotated) != 1 || rotated[0].Name != "MapiSequence" || rotated[0].Value == cookies[1].Value {
		t.Fatalf("invalid empty Execute response")
	}
	resp, _ = call(mailbox, "Disconnect", owner.Email, make([]byte, 4), cookies...)
	expect(resp, "15")
	cookies[1] = rotated[0]
	// A well-framed request with an unsupported ROP must return a binary failure.
	rop := []byte{0, 0, 4, 0, 5, 0, 5, 0, 5, 0, 1, 0, 0}
	unsupported := binary.LittleEndian.AppendUint32(make([]byte, 4), uint32(len(rop)))
	unsupported = append(append(unsupported, rop...), make([]byte, 8)...)
	resp, data = call(mailbox, "Execute", owner.Email, unsupported, cookies...)
	expect(resp, "0")
	if len(data) != 8 || binary.LittleEndian.Uint32(data) != 0x80040102 {
		t.Fatal("expected MAPI_E_NO_SUPPORT for nonempty ROP requests")
	}
	rotated = resp.Cookies()
	if len(rotated) != 1 {
		t.Fatal("missing updated sequence")
	}
	cookies[1] = rotated[0]
	resp, data = call(mailbox, "Disconnect", owner.Email, make([]byte, 4), cookies...)
	expect(resp, "0")
	if len(data) != 12 {
		t.Fatal("invalid Disconnect response body")
	}
	for _, cookie := range contextCookies(resp, mailbox) {
		if cookie.MaxAge != -1 {
			t.Fatal("session cookie not cleared")
		}
	}
	resp, _ = call(mailbox, "PING", owner.Email, nil, cookies...)
	expect(resp, "10")

	resp, data = call(addressBook, "Bind", owner.Email, make([]byte, 9))
	expect(resp, "0")
	cookies = contextCookies(resp, addressBook)
	if len(data) != 28 || bytes.Equal(data[8:24], make([]byte, 16)) {
		t.Fatal("invalid NSPI Bind response body")
	}
	lookup := func(dn string) []byte {
		var body [4]byte
		data := body[:]
		for _, unit := range utf16.Encode([]rune(dn)) {
			data = binary.LittleEndian.AppendUint16(data, unit)
		}
		return append(data, 0, 0, 0, 0, 0, 0)
	}
	resp, data = call(addressBook, "GetAddressBookUrl", owner.Email, lookup(owner.Email), cookies...)
	expect(resp, "0")
	want := lookup("https://mail.example.test/mapi/nspi?MailboxId=" + url.QueryEscape(owner.ID+"@example.test"))
	want = append(make([]byte, 4), want...)
	if !bytes.Equal(data, want) {
		t.Fatalf("invalid GetAddressBookUrl response: %x", data)
	}
	rotated = resp.Cookies()
	if len(rotated) != 1 {
		t.Fatal("missing updated sequence")
	}
	cookies[1] = rotated[0]
	resp, _ = call(addressBook, "Unbind", owner.Email, make([]byte, 8), cookies...)
	expect(resp, "0")

	// Reconnecting with the previous cookies replaces only this account's context.
	resp, _ = call(mailbox, "Connect", owner.Email, connect(owner.Email))
	expect(resp, "0")
	cookies = contextCookies(resp, mailbox)
	resp, _ = call(mailbox, "Connect", owner.Email, connect(owner.Email), cookies...)
	expect(resp, "0")
	resp, _ = call(mailbox, "PING", owner.Email, nil, cookies...)
	expect(resp, "10")
}
