package smime

import (
	"bytes"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"time"

	"github.com/smallstep/pkcs7"
)

const maxEntitySize = 24 << 20

// Select the interoperable AES profile once for this package's CMS writer.
// Encryption always wraps a signature so the recipient can authenticate the content.
func init() {
	pkcs7.ContentEncryptionAlgorithm = pkcs7.EncryptionAlgorithmAES128CBC
}

type SendOptions struct {
	Mode string `json:"mode"`
	Credentials
	Recipients [][]byte `json:"recipients,omitempty"`
}

type Info struct {
	Encrypted   bool   `json:"encrypted,omitempty"`
	Signature   string `json:"signature,omitempty"`
	Unsupported bool   `json:"unsupported,omitempty"`
}

type Message struct {
	Info
	Entity []byte
}

func (opts *SendOptions) Encrypting() bool {
	return opts.Mode == "sign_encrypt"
}

func Protect(raw []byte, opts *SendOptions, from string, recipients []string) ([]byte, error) {
	if opts.Mode != "sign" && !opts.Encrypting() {
		return nil, errors.New("invalid S/MIME mode")
	}
	if len(raw) > maxEntitySize {
		return nil, errors.New("S/MIME message is too large")
	}
	outer, entity, err := separateMIMEHeaders(raw)
	if err != nil {
		return nil, err
	}
	sender, err := opts.identity()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if !matchesEmail(sender.cert, from) {
		return nil, errIdentity
	}
	if err := checkUsage(sender.cert, x509.KeyUsageDigitalSignature|x509.KeyUsageContentCommitment, now); err != nil {
		return nil, err
	}
	signed, err := pkcs7.NewSignedData(entity)
	if err != nil {
		return nil, errors.New("could not initialize the S/MIME signature")
	}
	signed.SetDigestAlgorithm(pkcs7.OIDDigestAlgorithmSHA256)
	if err := signed.AddSignerChain(sender.cert, sender.key, sender.chain, pkcs7.SignerInfoConfig{}); err != nil {
		return nil, errors.New("could not sign with the S/MIME identity and certificate chain")
	}
	der, err := signed.Finish()
	if err != nil {
		return nil, errors.New("could not encode the S/MIME signature")
	}
	kind := "signed-data"
	if opts.Encrypting() {
		certs, err := encryptionRecipients(sender.cert, opts.Recipients, recipients, now)
		if err != nil {
			return nil, err
		}
		der, err = pkcs7.Encrypt(mimeEntity(kind, der), certs)
		if err != nil {
			return nil, errors.New("could not encrypt the S/MIME message")
		}
		kind = "enveloped-data"
	}
	return append(outer, mimeEntity(kind, der)...), nil
}

func encryptionRecipients(sender *x509.Certificate, files [][]byte, addresses []string, now time.Time) ([]*x509.Certificate, error) {
	if len(addresses) > 100 || len(files) > 100 {
		return nil, errors.New("too many S/MIME recipients")
	}
	if err := checkEncryptionCertificate(sender, now); err != nil {
		return nil, fmt.Errorf("the sender needs an encryption-capable certificate for the Sent copy: %w", err)
	}
	supplied := []*x509.Certificate{sender}
	for _, data := range files {
		cert, err := parseCertificate(data)
		if err != nil {
			return nil, err
		}
		supplied = append(supplied, cert)
	}
	selected := []*x509.Certificate{sender}
	seen := map[string]bool{string(sender.Raw): true}
	for _, address := range addresses {
		var match *x509.Certificate
		for _, cert := range supplied {
			if matchesEmail(cert, address) && checkEncryptionCertificate(cert, now) == nil {
				if match != nil && !match.Equal(cert) {
					return nil, fmt.Errorf("choose one public S/MIME certificate for %s", address)
				}
				match = cert
			}
		}
		if match == nil {
			return nil, fmt.Errorf("a valid public S/MIME encryption certificate is required for %s", address)
		}
		if !seen[string(match.Raw)] {
			selected = append(selected, match)
			seen[string(match.Raw)] = true
		}
	}
	return selected, nil
}

func mimeEntity(kind string, der []byte) []byte {
	var result bytes.Buffer
	fmt.Fprintf(&result, "Content-Type: application/pkcs7-mime; smime-type=%s; name=smime.p7m\r\nContent-Transfer-Encoding: base64\r\nContent-Disposition: attachment; filename=smime.p7m\r\n\r\n", kind)
	for start := 0; start < len(der); start += 57 {
		result.WriteString(base64.StdEncoding.EncodeToString(der[start:min(start+57, len(der))]))
		result.WriteString("\r\n")
	}
	return result.Bytes()
}

func separateMIMEHeaders(raw []byte) ([]byte, []byte, error) {
	header, body, found := bytes.Cut(raw, []byte("\r\n\r\n"))
	if !found {
		return nil, nil, errors.New("could not separate the MIME entity")
	}
	var outer, entity bytes.Buffer
	target := &outer
	for _, line := range bytes.Split(header, []byte("\r\n")) {
		if len(line) > 0 && line[0] != ' ' && line[0] != '\t' {
			target = &outer
			if bytes.HasPrefix(bytes.ToLower(line), []byte("content-")) {
				target = &entity
			}
		}
		target.Write(line)
		target.WriteString("\r\n")
	}
	entity.WriteString("\r\n")
	entity.Write(canonicalCRLF(body))
	return outer.Bytes(), entity.Bytes(), nil
}

// Open checks a signed message without requiring a private key. Enveloped
// content remains opaque until the owner explicitly requests decryption.
func Open(raw []byte) Message {
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return Message{}
	}
	return openEntity(m, fromAddress(m.Header))
}

func openEntity(m *mail.Message, from string) Message {
	media, params, _ := mime.ParseMediaType(m.Header.Get("Content-Type"))
	switch {
	case media == "multipart/signed" && signatureMedia(params["protocol"]):
		return openDetached(m, params["boundary"], from)
	case cmsMedia(media):
		der, err := readEncoding(m.Body, m.Header.Get("Content-Transfer-Encoding"))
		if err != nil {
			return Message{Info: Info{Unsupported: true}}
		}
		switch envelopeType(der, params["smime-type"]) {
		case "signed-data":
			return openSigned(der, nil, from)
		case "enveloped-data":
			return Message{Info: Info{Encrypted: true}}
		default:
			return Message{Info: Info{Unsupported: true}}
		}
	}
	return Message{}
}

func Decrypt(raw []byte, credentials *Credentials) (Message, error) {
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return Message{}, errors.New("invalid S/MIME message")
	}
	media, params, _ := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if !cmsMedia(media) {
		return Message{}, errors.New("this message does not contain a supported S/MIME envelope")
	}
	der, err := readEncoding(m.Body, m.Header.Get("Content-Transfer-Encoding"))
	if err != nil || envelopeType(der, params["smime-type"]) != "enveloped-data" {
		return Message{}, errors.New("this message does not contain a supported S/MIME envelope")
	}
	owner, err := credentials.identity()
	if err != nil {
		return Message{}, err
	}
	envelope, err := pkcs7.Parse(der)
	if err != nil {
		return Message{}, errors.New("could not decrypt with this S/MIME identity")
	}
	body, err := envelope.Decrypt(owner.cert, owner.key)
	if err != nil || len(body) > maxEntitySize {
		return Message{}, errors.New("could not decrypt with this S/MIME identity")
	}
	inner, err := mail.ReadMessage(bytes.NewReader(body))
	if err != nil {
		return Message{}, errors.New("invalid MIME content in the S/MIME envelope")
	}
	out := openEntity(inner, fromAddress(m.Header))
	if out.Unsupported || out.Encrypted || out.Signature == "invalid" {
		return Message{}, errors.New("the decrypted S/MIME content could not be validated")
	}
	if out.Entity == nil {
		out.Entity = body
	}
	out.Encrypted = true
	return out, nil
}

func fromAddress(header mail.Header) string {
	if len(header["From"]) == 1 {
		if address, err := mail.ParseAddress(header.Get("From")); err == nil {
			return address.Address
		}
	}
	return ""
}

func cmsMedia(media string) bool {
	return media == "application/pkcs7-mime" || media == "application/x-pkcs7-mime"
}

func signatureMedia(media string) bool {
	return strings.EqualFold(media, "application/pkcs7-signature") || strings.EqualFold(media, "application/x-pkcs7-signature")
}

func envelopeType(der []byte, declared string) string {
	var info struct {
		Type  asn1.ObjectIdentifier
		Value asn1.RawValue
	}
	if rest, err := asn1.Unmarshal(der, &info); err != nil || len(rest) != 0 {
		// A streaming CMS sender may use indefinite-length BER. The
		// CMS decoder still validates the payload when it is opened.
		return strings.ToLower(declared)
	}
	switch {
	case info.Type.Equal(pkcs7.OIDSignedData):
		return "signed-data"
	case info.Type.Equal(pkcs7.OIDEnvelopedData):
		return "enveloped-data"
	default:
		return ""
	}
}

func openSigned(der, detached []byte, from string) Message {
	bad := Message{Info: Info{Signature: "invalid"}}
	signed, err := pkcs7.Parse(der)
	if err != nil || len(signed.Signers) != 1 {
		return bad
	}
	if detached != nil {
		if len(signed.Content) != 0 {
			return bad
		}
		signed.Content = canonicalCRLF(detached)
	}
	status := verifySignature(signed, from, time.Now())
	return Message{Info: Info{Signature: status}, Entity: signed.Content}
}

func openDetached(m *mail.Message, boundary, from string) Message {
	bad := Message{Info: Info{Signature: "invalid"}}
	wire, err := readEncoding(m.Body, m.Header.Get("Content-Transfer-Encoding"))
	if err != nil || boundary == "" || len(boundary) > 70 {
		return bad
	}
	reader := multipart.NewReader(bytes.NewReader(wire), boundary)
	first, err := reader.NextRawPart()
	if err != nil {
		return bad
	}
	first.Close()
	signature, err := reader.NextRawPart()
	if err != nil {
		return bad
	}
	media, _, _ := mime.ParseMediaType(signature.Header.Get("Content-Type"))
	if !signatureMedia(media) {
		return bad
	}
	der, err := readEncoding(signature, signature.Header.Get("Content-Transfer-Encoding"))
	if err != nil {
		return bad
	}
	if _, err := reader.NextRawPart(); err != io.EOF {
		return bad
	}
	entity := firstRawPart(wire, boundary)
	if entity == nil {
		return bad
	}
	return openSigned(der, entity, from)
}

// mime/multipart exposes parsed headers only. A detached signature covers the
// original header bytes, boundary-adjacent line endings and body.
func firstRawPart(body []byte, boundary string) []byte {
	delimiter := []byte("--" + boundary)
	start := -1
	for offset := 0; offset < len(body); {
		line, _, _ := bytes.Cut(body[offset:], []byte("\n"))
		marker := bytes.TrimRight(line, "\r \t")
		if bytes.Equal(marker, delimiter) {
			if start >= 0 {
				part := bytes.TrimSuffix(body[start:offset], []byte("\n"))
				return bytes.TrimSuffix(part, []byte("\r"))
			}
			start = offset + len(line) + 1
		}
		offset += len(line) + 1
	}
	return nil
}

func readEncoding(body io.Reader, encoding string) ([]byte, error) {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		body = base64.NewDecoder(base64.StdEncoding, body)
	case "quoted-printable":
		body = quotedprintable.NewReader(body)
	}
	data, err := io.ReadAll(io.LimitReader(body, maxEntitySize+1))
	if len(data) > maxEntitySize {
		return nil, errors.New("S/MIME content is too large")
	}
	return data, err
}

func canonicalCRLF(raw []byte) []byte {
	if !bytes.Contains(raw, []byte("\n")) {
		return raw
	}
	var result bytes.Buffer
	result.Grow(len(raw))
	for offset, value := range raw {
		if value == '\n' && (offset == 0 || raw[offset-1] != '\r') {
			result.WriteByte('\r')
		}
		result.WriteByte(value)
	}
	return result.Bytes()
}
