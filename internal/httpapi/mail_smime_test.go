package httpapi

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/smime"
	"software.sslmate.com/src/go-pkcs12"
)

func TestWebMailSMIMESendAndRead(t *testing.T) {
	f := newFileFixture(t)
	const body = "Protected content"
	const password = "test-pkcs12-password"
	alice, _ := testSMIMEIdentity(t, "owner@example.com", password)
	bob, bobDER := testSMIMEIdentity(t, "reader@example.com", password)
	outsider, _ := testSMIMEIdentity(t, "editor@example.com", password)
	call := func(user int, method, path string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		wire, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, "https://mail.example.test"+path, bytes.NewReader(wire))
		r.Header.Set("Authorization", "Bearer "+f.tokens[user])
		w := httptest.NewRecorder()
		f.s.Handler().ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: expected %d, got %d %s", method, path, status, w.Code, w.Body.String())
		}
		return w
	}
	send := map[string]any{"to": []string{"reader@example.com"}, "subject": "SMIME check", "text": body}
	opts := &smime.SendOptions{Mode: "sign_encrypt", Credentials: smime.Credentials{PKCS12: alice, Password: password}}
	send["smime"] = opts
	call(0, "POST", "/api/v1/mail/send", send, http.StatusBadRequest)
	opts.Recipients = [][]byte{bobDER}
	send["bcc"] = []string{"editor@example.com"}
	call(0, "POST", "/api/v1/mail/send", send, http.StatusBadRequest)
	delete(send, "bcc")
	cleartext, err := json.Marshal(send)
	if err != nil {
		t.Fatal(err)
	}
	f.call(0, "POST", "/api/v1/mail/send", string(cleartext), http.StatusForbidden)
	call(0, "POST", "/api/v1/mail/send", send, http.StatusOK)
	readID := func(user int, folder string) string {
		t.Helper()
		rows, err := f.s.store.ListMailboxes(t.Context(), f.users[user])
		if err != nil {
			t.Fatal(err)
		}
		for _, box := range rows {
			if box.Name != folder {
				continue
			}
			messages, err := f.s.store.ListMessages(t.Context(), box.ID)
			if err != nil || len(messages) != 1 {
				t.Fatalf("expected one protected message in %s, got %d, error %v", folder, len(messages), err)
			}
			raw, err := f.s.ms.Read(messages[0].FilePath)
			if err != nil || bytes.Contains(raw, []byte(body)) {
				t.Fatalf("encrypted mailbox data contained plaintext or could not be read, error %v", err)
			}
			return messages[0].ID
		}
		t.Fatalf("folder %s is missing", folder)
		return ""
	}
	inbox := "/api/v1/mail/messages/" + readID(1, "INBOX")
	sent := "/api/v1/mail/messages/" + readID(0, "Sent")
	locked := call(1, "GET", inbox, nil, http.StatusOK).Body.String()
	if strings.Contains(locked, body) || !strings.Contains(locked, `"encrypted":true`) {
		t.Fatalf("unexpected encrypted reader response %s", locked)
	}

	call(1, "POST", inbox+"/smime", smime.Credentials{PKCS12: bob, Password: "wrong"}, http.StatusBadRequest)
	call(1, "POST", inbox+"/smime", smime.Credentials{PKCS12: outsider, Password: password}, http.StatusBadRequest)
	call(2, "POST", inbox+"/smime", smime.Credentials{PKCS12: bob, Password: password}, http.StatusForbidden)
	for _, item := range []struct {
		index int
		path  string
		p12   []byte
	}{{1, inbox, bob}, {0, sent, alice}} {
		decrypted := call(item.index, "POST", item.path+"/smime",
			smime.Credentials{PKCS12: item.p12, Password: password}, http.StatusOK)
		if !strings.Contains(decrypted.Body.String(), body) || !strings.Contains(decrypted.Body.String(), `"signature":"untrusted"`) ||
			!strings.Contains(decrypted.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("unexpected decrypted reader response %s", decrypted.Body.String())
		}
	}
	opts.Mode = "sign"
	opts.PKCS12 = bob
	call(0, "POST", "/api/v1/mail/send", send, http.StatusBadRequest)
}

func testSMIMEIdentity(t *testing.T, address, password string) ([]byte, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: address}, EmailAddresses: []string{address},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageEmailProtection},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	p12, err := pkcs12.Modern2023.Encode(key, cert, nil, password)
	if err != nil {
		t.Fatal(err)
	}
	return p12, der
}
