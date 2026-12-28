// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.

package flowsync_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/flowsync"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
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
	verifyFlowSyncMAPIHTTP(t, store)
}

func TestFlowSyncMAPIHTTPPostgres(t *testing.T) {
	store, _ := postgresfixture.Open(t)
	verifyFlowSyncMAPIHTTP(t, store)
}

func verifyFlowSyncMAPIHTTP(t *testing.T, store storage.Driver) {
	t.Helper()
	ctx := t.Context()
	layer := auth.NewLayer(store, config.LDAPConfig{}, config.MFAConfig{}, config.OIDCConfig{})
	// Every Execute authenticates; keep the HTTPS fixture focused on wire behavior.
	layer.Hasher = auth.Argon2id{Memory: 1024, Time: 1, Threads: 1}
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
	peer, err := store.CreateUser(ctx, &storage.User{
		TenantID: owner.TenantID, DomainID: owner.DomainID, Email: "peer@example.test", LocalPart: "peer",
		DisplayName: "Коллега", AuthSource: "local", PasswordHash: hash, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	mail := mailstore.New(t.TempDir())
	pim := seedMAPIPIM(t, store, mail, owner, peer, other)
	inbox, err := store.EnsureMailbox(ctx, owner.ID, "INBOX", mail.UserRoot(owner.Email))
	if err != nil {
		t.Fatal(err)
	}
	const projectFolder = "Проекты"
	if _, err := store.EnsureMailbox(ctx, owner.ID, projectFolder, mail.UserRoot(owner.Email)); err != nil {
		t.Fatal(err)
	}
	const subject = "Mail loaded from Tayga"
	const messageBody = "Actual message body"
	mimeLines := []string{
		"From: peer@example.test", "To: one@example.test", "Subject: " + subject,
		"MIME-Version: 1.0", "Content-Type: multipart/mixed; boundary=test-part", "",
		"--test-part", "Content-Type: text/plain; charset=UTF-8", "", messageBody,
		"--test-part", "Content-Type: application/octet-stream", "Content-Transfer-Encoding: base64",
		"Content-Disposition: attachment; filename=test.bin", "", "AAECAwQFBgc=", "--test-part--", "",
	}
	path, size, err := mail.Deliver(owner.Email, "INBOX", []byte(strings.Join(mimeLines, "\r\n")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.InsertMessage(ctx, &storage.Message{
		MailboxID: inbox.ID, FilePath: path, Size: size, Subject: subject,
		FromAddr: peer.Email, ToAddr: owner.Email, InternalDate: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		Server:   config.ServerConfig{Hostname: "mail.example.test"},
		HTTP:     config.HTTPConfig{PublicURL: "https://mail.example.test"},
		FlowSync: config.FlowSyncConfig{Enabled: true},
	}
	mux := http.NewServeMux()
	flowsync.Mount(mux, cfg, slog.Default(), store, layer, mail)
	disabled := httptest.NewRecorder()
	mux.ServeHTTP(disabled, httptest.NewRequest(http.MethodPost, "https://mail.example.test/mapi/emsmdb", nil))
	if disabled.Code != http.StatusNotFound {
		t.Fatalf("disabled endpoint returned %d", disabled.Code)
	}
	cfg.FlowSync.MAPIHTTPExperimental = true
	mux = http.NewServeMux()
	var sendAttempts atomic.Int32
	submitted := make(chan mapiTestSubmission, 4)
	var requestLog bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&requestLog, nil))
	var diagnostics flowsync.Diagnostics
	diagnostics.Mount(mux, cfg, logger, store, layer, mail, func(_ context.Context, user *storage.User, recipients []string, raw []byte) error {
		if sendAttempts.Add(1) == 1 {
			return errors.New("temporary submission failure")
		}
		submitted <- mapiTestSubmission{sender: user.Email, recipients: recipients, raw: raw}
		return nil
	})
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
	verifyMAPIProfile(t, cfg, store, layer, mail, owner, other)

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
	if s, err := diagnostics.Snapshot(ctx, store, owner.ID); err != nil || s.MAPISessions != 1 || len(s.Events) == 0 || s.Events[0].Command != "Connect" || s.Events[0].Code != "" {
		t.Fatalf("connect diagnostics: %+v %v", s, err)
	}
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
	sequence := func(resp *http.Response) {
		t.Helper()
		if updated := resp.Cookies(); len(updated) == 1 && updated[0].Name == "MapiSequence" {
			cookies[1] = updated[0]
		} else {
			t.Fatal("missing updated sequence")
		}
	}
	execute := func(request []byte) []byte {
		t.Helper()
		resp, data := call(mailbox, "Execute", owner.Email, request, cookies...)
		expect(resp, "0")
		sequence(resp)
		return data
	}
	const unused = 0xffffffff
	for _, invalid := range []struct {
		rop     []byte
		handles []uint32
		status  uint32
	}{
		{[]byte{0xf0, 0, 0}, []uint32{unused}, 0x80040102},
		{[]byte{0x01, 0, 0}, nil, 0x4b6},
	} {
		data = execute(mapiTestExecuteRequest(invalid.rop, 0x8008, false, invalid.handles...))
		if len(data) != 8 || binary.LittleEndian.Uint32(data) != invalid.status {
			t.Fatalf("Execute status = %x, want %x", data, invalid.status)
		}
	}
	logon := func(name string) []byte {
		rop := append([]byte{0xfe, 0, 0, 1}, make([]byte, 8)...)
		rop = binary.LittleEndian.AppendUint16(rop, uint16(len(name)+1))
		return append(append(rop, name...), 0)
	}
	rops, handles := mapiTestROPs(t, execute(mapiTestExecuteRequest(logon(other.Email), 0x8008, false, unused)))
	if len(rops) != 6 || binary.LittleEndian.Uint32(rops[2:]) != 0x80070005 || handles[0] != unused {
		t.Fatalf("foreign RopLogon = %x, handles = %v", rops, handles)
	}
	data = execute(mapiTestExecuteRequest(logon(owner.Email), 32, false, unused))
	if len(data) != 8 || binary.LittleEndian.Uint32(data) != 0x47d {
		t.Fatalf("Execute with insufficient output buffer = %x", data)
	}
	rops, handles = mapiTestROPs(t, execute(mapiTestExecuteRequest(logon(owner.Email), 0x8008, true, unused)))
	if len(rops) != 166 || binary.LittleEndian.Uint32(rops[2:]) != 0 || len(handles) != 1 || handles[0] == unused {
		t.Fatalf("own RopLogon = %x, handles = %v", rops, handles)
	}
	logonHandle := handles[0]
	addressTypes, _ := mapiTestROPs(t, execute(mapiTestExecuteRequest([]byte{0x49, 0, 0, 0x7b, 0, 0}, 0x8008, false, logonHandle)))
	wantAddressTypes := append([]byte{0x49, 0, 0, 0, 0, 0, 2, 0, 8, 0}, "SMTP\x00EX\x00"...)
	wantAddressTypes = append(wantAddressTypes, 0x7b, 0, 0, 0, 0, 0, 0, 0, 0, 0)
	if !bytes.Equal(addressTypes, wantAddressTypes) {
		t.Fatalf("AddressTypes and the following ROP returned %x, want %x", addressTypes, wantAddressTypes)
	}
	wrongHandle, _ := mapiTestROPs(t, execute(mapiTestExecuteRequest([]byte{0x49, 1, 0}, 0x8008, false, logonHandle)))
	if !bytes.Equal(wrongHandle, []byte{0x49, 0, 0xb9, 0x04, 0, 0}) {
		t.Fatalf("AddressTypes via a logon from another context: %x", wrongHandle)
	}
	mailboxProperties := mapiTestTags(0x07, 0, 0x661c001f, 0x661b0102, 0x67070102, 0x341d001f, 0x0e5c000b)
	ownerReply, _ := mapiTestROPs(t, execute(mapiTestExecuteRequest(mailboxProperties, 0x8008, false, logonHandle)))
	name := mapiTestUTF16(owner.DisplayName)
	if len(ownerReply) < 7+len(name)+2 || binary.LittleEndian.Uint32(ownerReply[2:]) != 0 || ownerReply[6] != 0 || !bytes.Equal(ownerReply[7:7+len(name)], name) {
		t.Fatalf("mailbox owner name unavailable: %x", ownerReply)
	}
	ownerFields := ownerReply[7+len(name):]
	entrySize := int(binary.LittleEndian.Uint16(ownerFields))
	if len(ownerFields) != 2+entrySize+2+16+len(mapiTestUTF16("Tayga"))+1 || !bytes.HasSuffix(ownerFields, append(mapiTestUTF16("Tayga"), 0)) {
		t.Fatalf("invalid Outlook mailbox metadata: %x", ownerFields)
	}
	ownerEntryID := ownerFields[2 : 2+entrySize]
	ownerGUID := ownerFields[2+entrySize:]
	if binary.LittleEndian.Uint16(ownerGUID) != 16 {
		t.Fatalf("invalid mailbox user GUID: %x", ownerGUID)
	}
	ownerGUID = ownerGUID[2:18]
	rootID := binary.LittleEndian.Uint64(rops[7:])
	foldersRoot := binary.LittleEndian.Uint64(rops[31:])
	inboxID := binary.LittleEndian.Uint64(rops[39:])
	outboxID := binary.LittleEndian.Uint64(rops[47:])
	sentID := binary.LittleEndian.Uint64(rops[55:])
	verifyMAPIFolderProperties(t, execute, logonHandle, inboxID)
	readFolders := binary.LittleEndian.AppendUint64([]byte{0x02, 0, 0, 1}, foldersRoot)
	readFolders = append(readFolders, 0, 0x04, 0, 1, 2, 0, 0x12, 0, 2, 0, 1, 0)
	readFolders = binary.LittleEndian.AppendUint32(readFolders, 0x3001001f)
	readFolders = append(readFolders, 0x15, 0, 2, 0, 1, 16, 0, 0x01, 0, 2, 0x01, 0, 1)
	rops, handles = mapiTestROPs(t, execute(mapiTestExecuteRequest(readFolders, 0x8008, false, logonHandle, unused, unused)))
	if len(rops) < 34 || rops[8] != 0x04 || !bytes.Contains(rops, mapiTestUTF16(projectFolder)) ||
		len(handles) != 3 || handles[1] != unused || handles[2] != unused {
		t.Fatalf("folder hierarchy read and release = %x, handles = %v", rops, handles)
	}
	openFolder := binary.LittleEndian.AppendUint64([]byte{0x02, 0, 0, 1}, inboxID)
	readContents := append(openFolder, 0, 0x05, 0, 1, 2, 0)
	readContents = append(readContents, 0x12, 0, 2, 0, 2, 0)
	readContents = binary.LittleEndian.AppendUint32(readContents, 0x0037001f)
	readContents = binary.LittleEndian.AppendUint32(readContents, 0x674a0014)
	readContents = append(readContents, 0x15, 0, 2, 0, 1, 1, 0)
	rops, handles = mapiTestROPs(t, execute(mapiTestExecuteRequest(readContents, 0x8008, false, logonHandle, unused, unused)))
	const queryStart = 8 + 10 + 7
	wantSubject := mapiTestUTF16(subject)
	if len(handles) != 3 || len(rops) != queryStart+10+len(wantSubject)+8 ||
		rops[0] != 0x02 || rops[8] != 0x05 || rops[18] != 0x12 || rops[queryStart] != 0x15 ||
		binary.LittleEndian.Uint16(rops[queryStart+7:]) != 1 || !bytes.Equal(rops[queryStart+10:len(rops)-8], wantSubject) {
		t.Fatalf("chained folder and contents read = %x, handles = %v", rops, handles)
	}
	messageID := binary.LittleEndian.Uint64(rops[len(rops)-8:])
	position := []byte{0x17, 0, 2}
	seek := append(append(bytes.Clone(position), 0x18, 0, 2, 0, 0, 0, 0, 0, 1), position...)
	rops, handles = mapiTestROPs(t, execute(mapiTestExecuteRequest(seek, 0x8008, false, handles...)))
	if len(rops) != 39 || !bytes.Equal(rops[:14], []byte{0x17, 2, 0, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0}) ||
		!bytes.Equal(rops[14:25], []byte{0x18, 2, 0, 0, 0, 0, 0, 0, 0, 0, 0}) ||
		!bytes.Equal(rops[25:], []byte{0x17, 2, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0}) {
		t.Fatalf("table cursor position and rewind = %x", rops)
	}
	openMessage := binary.LittleEndian.AppendUint64([]byte{0x03, 0, 1, 3, 0xff, 0x0f}, inboxID)
	openMessage = binary.LittleEndian.AppendUint64(append(openMessage, 0), messageID)
	openMessage = append(openMessage, 0x07, 0, 3, 0, 0, 1, 0, 1, 0)
	openMessage = binary.LittleEndian.AppendUint32(openMessage, 0x1000001f)
	rops, handles = mapiTestROPs(t, execute(mapiTestExecuteRequest(openMessage, 0x8008, false, append(handles, unused)...)))
	if len(rops) < 6 || len(handles) != 4 || handles[3] == unused || rops[0] != 0x03 ||
		binary.LittleEndian.Uint32(rops[2:]) != 0 || !bytes.Contains(rops, mapiTestUTF16(messageBody)[:len(messageBody)*2]) {
		t.Fatalf("message read = %x, handles = %v", rops, handles)
	}
	attachmentOps := []byte{0x21, 0, 3, 4, 0, 0x12, 0, 4, 0, 2, 0}
	attachmentOps = binary.LittleEndian.AppendUint32(attachmentOps, 0x0e210003)
	attachmentOps = binary.LittleEndian.AppendUint32(attachmentOps, 0x3707001f)
	attachmentOps = append(attachmentOps, 0x15, 0, 4, 0, 1, 1, 0)
	rops, handles = mapiTestROPs(t, execute(mapiTestExecuteRequest(attachmentOps, 0x8008, false, append(handles, unused)...)))
	if len(rops) != 27+len(mapiTestUTF16("test.bin")) || len(handles) != 5 || handles[4] == unused ||
		binary.LittleEndian.Uint16(rops[20:]) != 1 || !bytes.Equal(rops[27:], mapiTestUTF16("test.bin")) {
		t.Fatalf("attachment table = %x, handles = %v", rops, handles)
	}
	openStream := []byte{0x22, 0, 3, 4, 0, 0, 0, 0, 0, 0x2b, 0, 4, 5}
	openStream = binary.LittleEndian.AppendUint32(openStream, 0x37010102)
	openStream = append(openStream, 0, 0x2c, 0, 5, 3, 0)
	rops, handles = mapiTestROPs(t, execute(mapiTestExecuteRequest(openStream, 0x8008, false, append(handles, unused)...)))
	if len(rops) != 27 || len(handles) != 6 || handles[5] == unused ||
		binary.LittleEndian.Uint32(rops[12:]) != 8 || !bytes.Equal(rops[22:], []byte{3, 0, 0, 1, 2}) {
		t.Fatalf("attachment stream opening and first read = %x, handles = %v", rops, handles)
	}
	readTail := []byte{0x2c, 0, 5, 0xbe, 0xba, 16, 0, 0, 0, 0x2c, 0, 5, 5, 0}
	rops, _ = mapiTestROPs(t, execute(mapiTestExecuteRequest(readTail, 0x8008, false, handles...)))
	if !bytes.Equal(rops, []byte{0x2c, 5, 0, 0, 0, 0, 5, 0, 3, 4, 5, 6, 7, 0x2c, 5, 0, 0, 0, 0, 0, 0}) {
		t.Fatalf("remaining attachment stream and EOF = %x", rops)
	}
	verifyMAPIStoreAndTransfer(t, execute, handles, inboxID, messageID, subject)
	verifyMAPISynchronization(t, execute, store, mail, owner, inbox, logonHandle, foldersRoot, inboxID, projectFolder, pim)
	verifyMAPIWriting(t, execute, store, mail, owner, logonHandle, inboxID, &sendAttempts, submitted)
	verifyMAPIDelegateSend(t, execute, store, owner, peer, logonHandle, outboxID, &sendAttempts, submitted)
	verifyMAPIPIM(t, execute, store, owner, logonHandle, foldersRoot, inboxID, pim)
	verifyMAPIRules(t, execute, store, owner, logonHandle, inboxID, sentID)
	verifyMAPIOfflineReplica(t, execute, store, mail, owner, logonHandle, foldersRoot, inboxID)
	verifyMAPITableSorting(t, execute, store, owner, projectFolder, logonHandle)
	verifyTransportSend(t, execute, logonHandle, outboxID, owner.ID, owner.Email, &sendAttempts, submitted)

	register := binary.LittleEndian.AppendUint16([]byte{0x29, 0, 0, 1}, 0x001e)
	register = binary.LittleEndian.AppendUint64(append(register, 0), inboxID)
	register = binary.LittleEndian.AppendUint64(register, 0)
	rops, handles = mapiTestROPs(t, execute(mapiTestExecuteRequest(register, 0x8008, false, logonHandle, unused)))
	if len(rops) != 6 || binary.LittleEndian.Uint32(rops[2:]) != 0 || handles[1] == unused {
		t.Fatalf("register notifications: %x", rops)
	}
	notification := handles[1]
	resp, _ = call(mailbox, "NotificationWait", other.Email, make([]byte, 8), cookies...)
	expect(resp, "11")

	type waitResult struct {
		response *http.Response
		body     []byte
	}
	waited := make(chan waitResult, 1)
	waitCookies := append([]*http.Cookie(nil), cookies...)
	go func() {
		response, body := call(mailbox, "NotificationWait", owner.Email, make([]byte, 8), waitCookies...)
		waited <- waitResult{response, body}
	}()
	// An unrelated Execute can progress while NotificationWait holds the context.
	if data = execute(mapiTestExecuteRequest([]byte{0x7b, 0, 0}, 0x8008, false, logonHandle)); len(data) < 20 {
		t.Fatalf("Execute blocked by NotificationWait: %x", data)
	}
	path, size, err = mail.Deliver(owner.Email, "INBOX", []byte("Subject: Notification delivery\r\n\r\nNew mail"))
	if err != nil {
		t.Fatal(err)
	}
	notified, err := store.InsertMessage(ctx, &storage.Message{
		MailboxID: inbox.ID, FilePath: path, Size: size, Subject: "Notification delivery", InternalDate: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-waited:
		expect(event.response, "0")
		if len(event.body) != 16 || binary.LittleEndian.Uint32(event.body[8:]) != 1 {
			t.Fatalf("NotificationWait did not report pending events: %x", event.body)
		}
		for _, cookie := range event.response.Cookies() {
			if cookie.Name == "MapiSequence" {
				t.Fatal("parallel notification wait must not replace the Execute sequence cookie")
			}
		}
	case <-time.After(8 * time.Second):
		t.Fatal("deliver did not wake NotificationWait")
	}
	rops, _ = mapiTestROPs(t, execute(make([]byte, 16)))
	prefix := binary.LittleEndian.AppendUint32([]byte{0x2a}, notification)
	prefix = binary.LittleEndian.AppendUint16(append(prefix, 0), 0x8002)
	if !bytes.Contains(rops, prefix) || !bytes.Contains(rops, []byte("IPM.Note\x00")) {
		t.Fatalf("Execute did not deliver the NewMail notification: %x", rops)
	}
	if data = execute(make([]byte, 16)); !bytes.Equal(data, make([]byte, 20)) {
		t.Fatalf("notification was delivered twice: %x", data)
	}
	if err := store.DeleteMessage(ctx, notified.ID); err != nil {
		t.Fatal(err)
	}
	_ = mail.Delete(path)
	_ = execute(mapiTestExecuteRequest([]byte{1, 0, 0}, 0x8008, false, notification))
	searchID := verifyMAPICreateFolder(t, execute, store, owner.ID, logonHandle, rootID, foldersRoot)

	resp, data = call(mailbox, "Disconnect", owner.Email, make([]byte, 4), cookies...)
	expect(resp, "0")
	if s, err := diagnostics.Snapshot(ctx, store, owner.ID); err != nil || s.MAPISessions != 0 || len(s.Events) == 0 || s.Events[0].Command != "Disconnect" {
		t.Fatalf("disconnect diagnostics: %+v %v", s, err)
	}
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

	// The message ID remains usable in a fresh session before querying any table.
	resp, _ = call(mailbox, "Connect", owner.Email, connect(owner.Email))
	expect(resp, "0")
	cookies = contextCookies(resp, mailbox)
	rops, handles = mapiTestROPs(t, execute(mapiTestExecuteRequest(logon(owner.Email), 0x8008, false, unused)))
	if len(rops) != 166 || len(handles) != 1 || handles[0] == unused {
		t.Fatalf("reconnect logon: %x", rops)
	}
	search := append(binary.LittleEndian.AppendUint64([]byte{0x02, 0, 0, 1}, searchID), 0)
	search = append(search, 0x07, 0, 1, 0, 0, 1, 0, 1, 0)
	search = binary.LittleEndian.AppendUint32(search, 0x36010003)
	searchResult, _ := mapiTestROPs(t, execute(mapiTestExecuteRequest(search, 0x8008, false, handles[0], unused)))
	if len(searchResult) != 19 || binary.LittleEndian.Uint32(searchResult[15:]) != 2 {
		t.Fatalf("persisted search folder after new logon = %x", searchResult)
	}
	fromCache := binary.LittleEndian.AppendUint64([]byte{0x03, 0, 0, 1, 0xff, 0x0f}, inboxID)
	fromCache = binary.LittleEndian.AppendUint64(append(fromCache, 0), messageID)
	rops, handles = mapiTestROPs(t, execute(mapiTestExecuteRequest(fromCache, 0x8008, false, handles[0], unused)))
	if len(rops) < 6 || binary.LittleEndian.Uint32(rops[2:]) != 0 || !bytes.Contains(rops, wantSubject) ||
		len(handles) != 2 || handles[1] == unused {
		t.Fatalf("cannot open a synchronized message from a new session: %x", rops)
	}
	resp, _ = call(mailbox, "Disconnect", owner.Email, make([]byte, 4), cookies...)
	expect(resp, "0")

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
	resp, data = call(addressBook, "GetMailboxUrl", owner.Email, lookup("/o=Tayga/ou=FlowSync/cn=Configuration/cn=Servers/cn=Tayga"), cookies...)
	expect(resp, "0")
	sequence(resp)
	want = lookup("https://mail.example.test/mapi/emsmdb?MailboxId=" + url.QueryEscape(owner.ID+"@example.test"))
	if !bytes.Equal(data, append(make([]byte, 4), want...)) {
		t.Fatalf("invalid GetMailboxUrl response: %x", data)
	}
	resp, data = call(addressBook, "GetMailboxUrl", owner.Email, lookup(other.Email), cookies...)
	expect(resp, "0")
	sequence(resp)
	if len(data) != 14 || binary.LittleEndian.Uint32(data[4:]) != 0x8004010f {
		t.Fatalf("GetMailboxUrl exposed a different mailbox: %x", data)
	}
	if err := store.PutSetting(ctx, "domain.gal."+owner.DomainID, "true"); err != nil {
		t.Fatal(err)
	}
	names := binary.LittleEndian.AppendUint32([]byte{0, 0, 0, 0, 0xff}, 3)
	for _, name := range []string{owner.Email, peer.Email, other.Email} {
		names = append(append(names, name...), 0)
	}
	names = binary.LittleEndian.AppendUint32(names, 0)
	resp, data = call(addressBook, "DNToMId", owner.Email, names, cookies...)
	expect(resp, "0")
	sequence(resp)
	if len(data) != 29 || binary.LittleEndian.Uint64(data) != 0 || data[8] != 0xff ||
		binary.LittleEndian.Uint32(data[9:]) != 3 || binary.LittleEndian.Uint32(data[13:]) == 0 ||
		binary.LittleEndian.Uint32(data[17:]) == 0 || binary.LittleEndian.Uint32(data[21:]) != 0 {
		t.Fatalf("DNToMId did not limit lookup to the domain: %x", data)
	}
	ownerMID, peerMID := binary.LittleEndian.Uint32(data[13:]), binary.LittleEndian.Uint32(data[17:])
	properties := append([]byte{0, 0, 0, 0, 0xff}, make([]byte, 36)...)
	binary.LittleEndian.PutUint32(properties[5+8:], binary.LittleEndian.Uint32(data[17:]))
	binary.LittleEndian.PutUint32(properties[5+24:], 1252)
	properties = binary.LittleEndian.AppendUint32(append(properties, 0xff), 1)
	properties = binary.LittleEndian.AppendUint32(properties, 0x39fe001f)
	properties = binary.LittleEndian.AppendUint32(properties, 0)
	resp, data = call(addressBook, "GetProps", owner.Email, properties, cookies...)
	expect(resp, "0")
	sequence(resp)
	if len(data) < 22 || binary.LittleEndian.Uint64(data) != 0 || !bytes.Contains(data, mapiTestUTF16(peer.Email)) {
		t.Fatalf("GetProps after domain user lookup: %x", data)
	}
	if _, err := store.SaveAlias(ctx, &storage.Alias{UserID: owner.ID, DomainID: owner.DomainID, LocalPart: "extra"}); err != nil {
		t.Fatal(err)
	}
	identityProps := append([]byte(nil), properties[:41]...)
	binary.LittleEndian.PutUint32(identityProps[13:], ownerMID)
	identityProps = binary.LittleEndian.AppendUint32(append(identityProps, 0xff), 3)
	identityProps = binary.LittleEndian.AppendUint32(identityProps, 0x8c6d0102)
	identityProps = binary.LittleEndian.AppendUint32(identityProps, 0x0fff0102)
	identityProps = binary.LittleEndian.AppendUint32(identityProps, 0x800f101f)
	identityProps = binary.LittleEndian.AppendUint32(identityProps, 0)
	resp, identityReply := call(addressBook, "GetProps", owner.Email, identityProps, cookies...)
	expect(resp, "0")
	sequence(resp)
	if len(identityReply) < 17 || binary.LittleEndian.Uint64(identityReply) != 0 || binary.LittleEndian.Uint32(identityReply[13:]) != 3 {
		t.Fatalf("invalid NSPI identity reply: %x", identityReply)
	}
	identityReply = identityReply[17:]
	for _, property := range []struct {
		tag   uint32
		value []byte
	}{{0x8c6d0102, ownerGUID}, {0x0fff0102, ownerEntryID}} {
		want := binary.LittleEndian.AppendUint32(nil, property.tag)
		want = binary.LittleEndian.AppendUint32(append(want, 0xff), uint32(len(property.value)))
		want = append(want, property.value...)
		if !bytes.HasPrefix(identityReply, want) {
			t.Fatalf("address book identity 0x%08x differs from mailbox metadata: %x", property.tag, identityReply)
		}
		identityReply = identityReply[len(want):]
	}
	proxyAddresses := binary.LittleEndian.AppendUint32(nil, 0x800f101f)
	proxyAddresses = binary.LittleEndian.AppendUint32(append(proxyAddresses, 0xff), 3)
	for _, address := range []string{"SMTP:" + owner.Email, "X500:/o=Tayga/ou=FlowSync/cn=Recipients/cn=" + owner.ID, "smtp:extra@example.test"} {
		proxyAddresses = append(append(proxyAddresses, 0xff), mapiTestUTF16(address)...)
	}
	proxyAddresses = binary.LittleEndian.AppendUint32(proxyAddresses, 0)
	if !bytes.Equal(identityReply, proxyAddresses) {
		t.Fatalf("incorrect address book proxy addresses: %x", identityReply)
	}
	verifyNSPIHTTP(t, func(op string, payload []byte, status string) []byte {
		t.Helper()
		response, body := call(addressBook, op, owner.Email, payload, cookies...)
		expect(response, status)
		if status == "0" {
			sequence(response)
		}
		return body
	}, store, owner, peer, other, ownerMID, peerMID)
	if err := store.PutSetting(ctx, "domain.gal."+owner.DomainID, "false"); err != nil {
		t.Fatal(err)
	}
	resp, data = call(addressBook, "GetProps", owner.Email, properties, cookies...)
	expect(resp, "0")
	sequence(resp)
	if len(data) != 17 || binary.LittleEndian.Uint32(data[4:]) != 0x8004010f || data[12] != 0 {
		t.Fatalf("GetProps after disabling the domain GAL: %x", data)
	}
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
	server.Close()
	var mailboxRead, directoryRead, missingDirectoryEntry bool
	for _, line := range bytes.Split(requestLog.Bytes(), []byte{'\n'}) {
		if !bytes.Contains(line, []byte(`"mapi_property_reads"`)) {
			continue
		}
		var logged struct {
			PayloadStatus string `json:"mapi_payload_status"`
			Reads         []struct {
				Operation, Object, Status string
				Tags                      []string
			} `json:"mapi_property_reads"`
		}
		if err := json.Unmarshal(line, &logged); err != nil {
			t.Fatal(err)
		}
		for _, read := range logged.Reads {
			for _, tag := range read.Tags {
				if strings.Contains(tag, peer.Email) || strings.Contains(tag, subject) || strings.Contains(tag, messageBody) {
					t.Fatal("MAPI property value appeared in request log")
				}
				if read.Operation == "RopGetPropertiesSpecific" && read.Object == "inbox" && read.Status == "0x00000000" && tag == "0x36d00102:0x00000000:48" {
					mailboxRead = true
				}
				if read.Operation == "GetProps" && read.Object == "directory_user" && read.Status == "0x00000000" && strings.HasPrefix(tag, "0x39fe001f:0x00000000:") {
					directoryRead = true
				}
			}
			if read.Operation == "GetProps" && read.Object == "directory_entry" && read.Status == "0x8004010f" && logged.PayloadStatus == read.Status {
				missingDirectoryEntry = true
			}
		}
	}
	if !mailboxRead || !directoryRead || !missingDirectoryEntry {
		t.Fatalf("missing property traces: mailbox=%t directory=%t missing entry=%t", mailboxRead, directoryRead, missingDirectoryEntry)
	}
}

func mapiTestExecuteRequest(rops []byte, maxOutput uint32, xor bool, handles ...uint32) []byte {
	payload := binary.LittleEndian.AppendUint16(nil, uint16(len(rops)+2))
	payload = append(payload, rops...)
	for _, handle := range handles {
		payload = binary.LittleEndian.AppendUint32(payload, handle)
	}
	flags := uint16(4)
	if xor {
		flags |= 2
		for i := range payload {
			payload[i] ^= 0xa5
		}
	}
	data := binary.LittleEndian.AppendUint32(make([]byte, 4), uint32(len(payload)+8))
	data = binary.LittleEndian.AppendUint16(append(data, 0, 0), flags)
	data = binary.LittleEndian.AppendUint16(data, uint16(len(payload)))
	data = binary.LittleEndian.AppendUint16(data, uint16(len(payload)))
	data = binary.LittleEndian.AppendUint32(append(data, payload...), maxOutput)
	return binary.LittleEndian.AppendUint32(data, 0)
}

func mapiTestROPs(t *testing.T, data []byte) ([]byte, []uint32) {
	t.Helper()
	if len(data) < 30 || !bytes.Equal(data[:12], make([]byte, 12)) ||
		int(binary.LittleEndian.Uint32(data[12:])) != len(data)-20 || binary.LittleEndian.Uint16(data[18:]) != 4 {
		t.Fatalf("invalid successful Execute response: %x", data)
	}
	offset := 24 + int(binary.LittleEndian.Uint16(data[24:]))
	handleEnd := len(data) - 4
	if offset < 26 || offset > handleEnd || (handleEnd-offset)%4 != 0 {
		t.Fatalf("invalid ROP size in Execute response: %x", data)
	}
	var handles []uint32
	for pos := offset; pos < handleEnd; pos += 4 {
		handles = append(handles, binary.LittleEndian.Uint32(data[pos:]))
	}
	return data[26:offset], handles
}

func mapiTestUTF16(value string) []byte {
	var data []byte
	for _, unit := range utf16.Encode([]rune(value)) {
		data = binary.LittleEndian.AppendUint16(data, unit)
	}
	return append(data, 0, 0)
}

func verifyMAPIProfile(t *testing.T, cfg *config.Config, store storage.Driver, authn *auth.Layer, mail *mailstore.Store, owner, foreign *storage.User) {
	t.Helper()
	preview := *cfg
	preview.FlowSync.MAPIHTTPAutodiscover = true
	mux := http.NewServeMux()
	flowsync.Mount(mux, &preview, slog.Default(), store, authn, mail)
	call := func(scheme, actor, address, agent, capability string) (*httptest.ResponseRecorder, string) {
		t.Helper()
		body := "<Autodiscover><Request><EMailAddress>" + address + "</EMailAddress></Request></Autodiscover>"
		req := httptest.NewRequest(http.MethodPost, scheme+"://mail.example.test/autodiscover/autodiscover.xml", strings.NewReader(body))
		req.Header.Set("X-MapiHttpCapability", capability)
		req.Header.Set("User-Agent", agent)
		if actor != "" {
			req.SetBasicAuth(actor, "test-password")
		}
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, req)
		return out, out.Body.String()
	}
	out, _ := call("https", "", owner.Email, "Microsoft Outlook Windows", "1")
	if out.Code != http.StatusUnauthorized || out.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("preview profile must authenticate the user: %d", out.Code)
	}
	out, profileXML := call("https", owner.Email, owner.Email, "Microsoft Outlook Windows", "2")
	mailbox := url.QueryEscape(owner.ID + "@example.test")
	if out.Code != http.StatusOK || !strings.Contains(profileXML, `<Protocol Type="mapiHttp" Version="1">`) ||
		!strings.Contains(profileXML, `/mapi/emsmdb/?MailboxId=`+mailbox) || !strings.Contains(profileXML, `/mapi/nspi/?MailboxId=`+mailbox) ||
		!strings.Contains(profileXML, `/o=Tayga/ou=FlowSync/cn=Recipients/cn=`+owner.ID) {
		t.Fatalf("authenticated preview response: %s", profileXML)
	}
	var response struct {
		Protocols []struct {
			Transport   string `xml:"Type,attr"`
			Service     string `xml:"Type"`
			ExternalEWS string `xml:"External>Protocol>EwsUrl"`
			InternalEWS string `xml:"Internal>Protocol>EwsUrl"`
		} `xml:"Response>Account>Protocol"`
	}
	if err := xml.Unmarshal([]byte(profileXML), &response); err != nil {
		t.Fatal(err)
	}
	protocols := response.Protocols
	if len(protocols) != 2 || protocols[0].Transport != "mapiHttp" || protocols[1].Service != "WEB" {
		t.Fatalf("want only MAPI/HTTP and WEB protocols: %+v", protocols)
	}
	wantEWS := "https://mail.example.test/EWS/Exchange.asmx"
	if protocols[1].ExternalEWS != wantEWS || protocols[1].InternalEWS != wantEWS {
		t.Fatalf("EWS URLs missing from the WEB protocol: %+v", protocols[1])
	}
	for _, parameters := range [][4]string{
		{"https", foreign.Email, "Microsoft Outlook Windows", "1"},
		{"https", owner.Email, "MacOutlook", "1"},
		{"https", owner.Email, "Microsoft Outlook Windows", "invalid"},
		{"http", owner.Email, "Microsoft Outlook Windows", "1"},
	} {
		out, profileXML = call(parameters[0], owner.Email, parameters[1], parameters[2], parameters[3])
		if out.Code != http.StatusOK || strings.Contains(profileXML, "mapiHttp") || !strings.Contains(profileXML, "/EWS/Exchange.asmx") {
			t.Fatalf("MAPI profile leaked outside the authenticated HTTPS preview: %s", profileXML)
		}
	}
}
