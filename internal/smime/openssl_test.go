package smime

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestOpenSSLSMIMEInteroperability(t *testing.T) {
	openssl, err := exec.LookPath("openssl")
	if err != nil {
		t.Skip("OpenSSL is unavailable")
	}
	work := t.TempDir()
	cert, key := filepath.Join(work, "sender.pem"), filepath.Join(work, "sender.key")
	generate := exec.Command(openssl, "req", "-new", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
		"-subj", "/CN=Sender/emailAddress=sender@example.test", "-addext", "subjectAltName=email:sender@example.test",
		"-addext", "basicConstraints=critical,CA:FALSE", "-addext", "extendedKeyUsage=emailProtection",
		"-keyout", key, "-out", cert)
	if output, err := generate.CombinedOutput(); err != nil {
		t.Fatalf("OpenSSL could not make test certificate: %v %s", err, output)
	}
	entity := []byte("Content-Type: text/plain; charset=utf-8\r\n\r\nDetached signature check\r\n")
	sign := exec.Command(openssl, "cms", "-sign", "-outform", "SMIME", "-md", "sha256", "-signer", cert, "-inkey", key)
	sign.Stdin = bytes.NewReader(entity)
	signed, err := sign.Output()
	if err != nil {
		t.Fatal(err)
	}
	message := append([]byte("From: sender@example.test\r\n"), signed...)
	view := Open(message)
	if view.Signature != "untrusted" || !bytes.Contains(view.Entity, []byte("Detached signature check")) {
		t.Fatalf("unexpected result %+v", view.Info)
	}
	modified := bytes.Replace(message, []byte("Detached signature check"), []byte("Changed after signing"), 1)
	if status := Open(modified).Signature; status != "invalid" {
		t.Fatalf("modified detached signature status %q", status)
	}
	impersonated := bytes.Replace(message, []byte("From: sender@example.test"), []byte("From: someone@example.test"), 1)
	if status := Open(impersonated).Signature; status != "sender_mismatch" {
		t.Fatalf("wrong sender signature status %q", status)
	}
	export := exec.Command(openssl, "pkcs12", "-export", "-in", cert, "-inkey", key, "-passout", "pass:smime-test")
	pfx, err := export.Output()
	if err != nil {
		t.Fatal(err)
	}
	outer := append([]byte("From: sender@example.test\r\nMIME-Version: 1.0\r\n"), entity...)
	for _, mode := range []string{"sign", "sign_encrypt"} {
		t.Run(mode, func(t *testing.T) {
			options := &SendOptions{Mode: mode, Credentials: Credentials{
				PKCS12: bytes.Clone(pfx), Password: "smime-test",
			}}
			protected, err := Protect(outer, options, "sender@example.test", []string{"sender@example.test"})
			if err != nil {
				t.Fatal(err)
			}
			if options.Encrypting() {
				decrypt := exec.Command(openssl, "cms", "-decrypt", "-inform", "SMIME", "-recip", cert, "-inkey", key)
				decrypt.Stdin = bytes.NewReader(protected)
				protected, err = decrypt.Output()
				if err != nil {
					t.Fatalf("OpenSSL could not decrypt the outgoing envelope: %v", err)
				}
			}
			verify := exec.Command(openssl, "cms", "-verify", "-inform", "SMIME", "-noverify")
			verify.Stdin = bytes.NewReader(protected)
			content, err := verify.Output()
			if err != nil || !bytes.Equal(content, entity) {
				t.Fatalf("OpenSSL could not verify the outgoing signature or entity: %v (%q)", err, content)
			}
		})
	}
}
