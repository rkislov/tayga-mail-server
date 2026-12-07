package smime

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/x509"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"strings"
	"time"

	"github.com/smallstep/pkcs7"
	"software.sslmate.com/src/go-pkcs12"
)

const maxCertificateSize = 1 << 20

var (
	emailOID    = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 1}
	errIdentity = errors.New("S/MIME certificate does not match the email address")
	errUsage    = errors.New("S/MIME certificate is expired or does not allow this use")
	errRSA      = errors.New("S/MIME encryption requires an RSA certificate with key encipherment")
)

type Credentials struct {
	PKCS12   []byte `json:"pkcs12"`
	Password string `json:"password"`
}

type identity struct {
	key   crypto.Signer
	cert  *x509.Certificate
	chain []*x509.Certificate
}

func (credential *Credentials) identity() (identity, error) {
	if len(credential.PKCS12) == 0 || len(credential.PKCS12) > maxCertificateSize || len(credential.Password) > 1024 {
		return identity{}, errors.New("a PKCS#12 file and its password are required")
	}
	defer clear(credential.PKCS12)
	key, cert, chain, err := pkcs12.DecodeChain(credential.PKCS12, credential.Password)
	credential.Password = ""
	signer, ok := key.(crypto.Signer)
	if err != nil || !ok || cert == nil || !allowedPublicKey(cert.PublicKey) {
		return identity{}, errors.New("could not open a supported S/MIME identity from the PKCS#12 file")
	}
	keyDER, err := x509.MarshalPKIXPublicKey(signer.Public())
	if err != nil || !bytes.Equal(keyDER, cert.RawSubjectPublicKeyInfo) {
		return identity{}, errors.New("the private key does not match the S/MIME certificate")
	}
	return identity{key: signer, cert: cert, chain: chain}, nil
}

func allowedPublicKey(key any) bool {
	switch public := key.(type) {
	case *rsa.PublicKey:
		return public.N.BitLen() >= 2048 && public.N.BitLen() <= 8192
	case *ecdsa.PublicKey:
		return public.Params().BitSize >= 256
	default:
		return false
	}
}

func matchesEmail(cert *x509.Certificate, address string) bool {
	if address == "" || cert.IsCA {
		return false
	}
	for _, name := range cert.EmailAddresses {
		if strings.EqualFold(name, address) {
			return true
		}
	}
	if len(cert.EmailAddresses) == 0 {
		for _, attribute := range cert.Subject.Names {
			if name, ok := attribute.Value.(string); ok && attribute.Type.Equal(emailOID) && strings.EqualFold(name, address) {
				return true
			}
		}
	}
	return false
}

func checkUsage(cert *x509.Certificate, usage x509.KeyUsage, now time.Time) error {
	if now.Before(cert.NotBefore) || now.After(cert.NotAfter) || cert.IsCA || len(cert.UnhandledCriticalExtensions) > 0 || (cert.KeyUsage != 0 && cert.KeyUsage&usage == 0) {
		return errUsage
	}
	if len(cert.ExtKeyUsage)+len(cert.UnknownExtKeyUsage) != 0 {
		for _, purpose := range cert.ExtKeyUsage {
			if purpose == x509.ExtKeyUsageEmailProtection || purpose == x509.ExtKeyUsageAny {
				return nil
			}
		}
		return errUsage
	}
	return nil
}

func checkEncryptionCertificate(cert *x509.Certificate, now time.Time) error {
	if _, rsaKey := cert.PublicKey.(*rsa.PublicKey); !rsaKey || !allowedPublicKey(cert.PublicKey) {
		return errRSA
	}
	return checkUsage(cert, x509.KeyUsageKeyEncipherment, now)
}

func parseCertificate(raw []byte) (*x509.Certificate, error) {
	if len(raw) == 0 || len(raw) > maxCertificateSize {
		return nil, errors.New("invalid public S/MIME certificate")
	}
	if block, _ := pem.Decode(raw); block != nil {
		if block.Type != "CERTIFICATE" {
			return nil, errors.New("only public X.509 certificates may be attached for S/MIME recipients")
		}
		raw = block.Bytes
	}
	cert, err := x509.ParseCertificate(raw)
	if err != nil {
		return nil, errors.New("invalid public S/MIME certificate")
	}
	return cert, nil
}

func verifySignature(signed *pkcs7.PKCS7, from string, now time.Time) string {
	signer := signed.GetOnlySigner()
	if signer == nil || !allowedPublicKey(signer.PublicKey) {
		return "invalid"
	}
	digest := signed.Signers[0].DigestAlgorithm.Algorithm
	if !digest.Equal(pkcs7.OIDDigestAlgorithmSHA256) && !digest.Equal(pkcs7.OIDDigestAlgorithmSHA384) && !digest.Equal(pkcs7.OIDDigestAlgorithmSHA512) {
		return "invalid"
	}
	if signed.Verify() != nil {
		return "invalid"
	}
	if !matchesEmail(signer, from) {
		return "sender_mismatch"
	}
	if checkUsage(signer, x509.KeyUsageDigitalSignature|x509.KeyUsageContentCommitment, now) != nil {
		return "untrusted"
	}
	intermediates := x509.NewCertPool()
	for _, cert := range signed.Certificates {
		if !cert.Equal(signer) {
			intermediates.AddCert(cert)
		}
	}
	if _, err := signer.Verify(x509.VerifyOptions{Intermediates: intermediates, CurrentTime: now,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageEmailProtection}}); err != nil {
		return "untrusted"
	}
	return "trusted"
}
