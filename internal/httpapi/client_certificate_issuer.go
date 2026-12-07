package httpapi

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math/big"
	"text/template"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"software.sslmate.com/src/go-pkcs12"
)

type clientCertificateIssuer struct {
	key   crypto.Signer
	chain []*x509.Certificate
}

func loadClientCertificateIssuer(cfg config.ClientCertificateAuthConfig, roots *x509.CertPool) (*clientCertificateIssuer, error) {
	pair, err := tls.LoadX509KeyPair(cfg.IssuerCertFile, cfg.IssuerKeyFile)
	if err != nil {
		return nil, fmt.Errorf("client_certificate_auth: load issuing certificate and key: %w", err)
	}
	signer, ok := pair.PrivateKey.(crypto.Signer)
	if !ok || pair.Leaf == nil || !pair.Leaf.IsCA || pair.Leaf.KeyUsage&x509.KeyUsageCertSign == 0 {
		return nil, fmt.Errorf("client_certificate_auth: issuer must be a CA permitted to sign certificates")
	}
	intermediates := x509.NewCertPool()
	for _, der := range pair.Certificate[1:] {
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, fmt.Errorf("client_certificate_auth: parse issuing chain: %w", err)
		}
		intermediates.AddCert(cert)
	}
	chains, err := pair.Leaf.Verify(x509.VerifyOptions{
		Roots: roots, Intermediates: intermediates, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
	if err != nil {
		return nil, fmt.Errorf("client_certificate_auth: issuer must chain to ca_file for client authentication: %w", err)
	}
	return &clientCertificateIssuer{key: signer, chain: chains[0]}, nil
}

type mobileCertificateBundle struct {
	Certificate storage.ClientCertificate `json:"certificate"`
	Password    string                    `json:"password"`
	Filename    string                    `json:"filename"`
	MIMEType    string                    `json:"mime_type"`
	Content     []byte                    `json:"content"`
}

func (issuer *clientCertificateIssuer) issue(email, label, platform string, now time.Time) (mobileCertificateBundle, error) {
	var bundle mobileCertificateBundle
	// Truncate to the precision serialized in X.509 and persisted in storage.
	now = now.UTC().Truncate(time.Second)
	expires := now.AddDate(0, 0, 90)
	for _, ca := range issuer.chain {
		if now.Before(ca.NotBefore) || !now.Before(ca.NotAfter) {
			return bundle, fmt.Errorf("client certificate issuer is outside its validity period")
		}
		if ca.NotAfter.Before(expires) {
			expires = ca.NotAfter
		}
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return bundle, err
	}
	// The range excludes zero and fits a positive RFC 5280 serial.
	serial, err := rand.Int(rand.Reader, new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 128), big.NewInt(1)))
	if err != nil {
		return bundle, err
	}
	serial.Add(serial, big.NewInt(1))
	leaf := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: email}, EmailAddresses: []string{email},
		NotBefore: now.Add(-time.Minute), NotAfter: expires,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	raw, err := x509.CreateCertificate(rand.Reader, leaf, issuer.chain[0], key.Public(), issuer.key)
	if err != nil {
		return bundle, err
	}
	cert, err := x509.ParseCertificate(raw)
	if err != nil {
		return bundle, err
	}
	var passwordBytes [24]byte
	if _, err := rand.Read(passwordBytes[:]); err != nil {
		return bundle, err
	}
	bundle.Password = base64.RawURLEncoding.EncodeToString(passwordBytes[:])
	bundle.Filename = "tayga-client-android.p12"
	bundle.MIMEType = "application/x-pkcs12"
	encoder := pkcs12.Modern2023
	if platform == "ios" {
		// Older Apple importers require the SHA-1 MAC and legacy PBE.
		// The package password has 192 bits of independent random entropy.
		encoder = pkcs12.LegacyDES
	}
	bundle.Content, err = encoder.Encode(key, cert, issuer.chain, bundle.Password)
	if err != nil {
		return mobileCertificateBundle{}, err
	}
	fingerprint := sha256.Sum256(raw)
	bundle.Certificate = storage.ClientCertificate{
		Fingerprint: hex.EncodeToString(fingerprint[:]), Label: label, Platform: platform,
		IssuedAt: now.Unix(), ExpiresAt: expires.Unix(),
	}
	if platform == "ios" {
		var profile bytes.Buffer
		id := storage.NewID()
		err = iosClientProfile.Execute(&profile, struct{ ID, PayloadID, Identity string }{
			ID: id, PayloadID: storage.NewID(), Identity: base64.StdEncoding.EncodeToString(bundle.Content),
		})
		if err != nil {
			return mobileCertificateBundle{}, err
		}
		bundle.Filename = "tayga-client-iphone.mobileconfig"
		bundle.MIMEType = "application/x-apple-aspen-config"
		bundle.Content = profile.Bytes()
	}
	return bundle, nil
}

var iosClientProfile = template.Must(template.New("client-certificate-profile").Parse(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>PayloadType</key><string>Configuration</string>
	<key>PayloadVersion</key><integer>1</integer>
	<key>PayloadIdentifier</key><string>com.tayga.client-auth.{{.ID}}</string>
	<key>PayloadUUID</key><string>{{.ID}}</string>
	<key>PayloadDisplayName</key><string>Tayga Mail — Client Certificate</string>
	<key>PayloadContent</key>
	<array>
		<dict>
			<key>PayloadType</key><string>com.apple.security.pkcs12</string>
			<key>PayloadVersion</key><integer>1</integer>
			<key>PayloadIdentifier</key><string>com.tayga.client-auth.{{.ID}}.identity</string>
			<key>PayloadUUID</key><string>{{.PayloadID}}</string>
			<key>PayloadDisplayName</key><string>Tayga Mail — Client Identity</string>
			<key>PayloadCertificateFileName</key><string>tayga-client.p12</string>
			<key>PayloadContent</key><data>{{.Identity}}</data>
		</dict>
	</array>
</dict>
</plist>
`))
