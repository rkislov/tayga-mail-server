package tlsutil

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SIPServerCertificate retrieves the independently managed SIP certificate.
// A nil result means that the SIP listener can use its YAML-configured fallback.
func (m *Manager) SIPServerCertificate(host string) (*tls.Certificate, error) {
	m.sipMu.Lock()
	defer m.sipMu.Unlock()
	if !m.sipLoaded {
		pair, err := os.ReadFile(m.sipCertificatePath())
		switch {
		case err == nil:
			cert, err := tls.X509KeyPair(pair, pair)
			if err != nil {
				return nil, fmt.Errorf("read SIP certificate: %w", err)
			}
			m.sipCert = &cert
		case !errors.Is(err, os.ErrNotExist):
			return nil, err
		}
		m.sipLoaded = true
	}
	if cert := m.sipCert; cert != nil {
		if err := cert.Leaf.VerifyHostname(host); err != nil {
			return nil, nil
		}
	}
	return m.sipCert, nil
}

func (m *Manager) sipCertificatePath() string {
	if m.cfg != nil && m.cfg.SIP.TLS != nil && strings.TrimSpace(m.cfg.TLS.CertsDir) == "" && m.cfg.TLS.CertFile == "" {
		return filepath.Join(filepath.Dir(m.cfg.Mailstore.Root), "certs", "sip-active.pem")
	}
	return filepath.Join(m.certsDir(), "sip-active.pem")
}

func (m *Manager) IssueSIPCertificate(host string, days int) error {
	if host == "" || days < 1 || days > 3650 {
		return fmt.Errorf("SIP host and validity of 1–3650 days required")
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	public, err := selfSignedCertificate(key, []string{host}, days)
	if err != nil {
		return err
	}
	private := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	pair := append(public, private...)
	cert, err := tls.X509KeyPair(pair, pair)
	if err != nil {
		return err
	}
	if err = cert.Leaf.VerifyHostname(host); err != nil {
		return err
	}
	m.sipMu.Lock()
	defer m.sipMu.Unlock()
	path := m.sipCertificatePath()
	if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".sip-certificate-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(pair); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	m.sipCert, m.sipLoaded = &cert, true
	return nil
}

func (m *Manager) SIPCertificateInfo(host string) (*CertEntry, error) {
	cert, err := m.SIPServerCertificate(host)
	if err != nil || cert == nil {
		return nil, err
	}
	entry := &CertEntry{ID: "sip", Name: "SIP", Source: SourceSelfSigned, Active: true}
	fillEntryMeta(entry, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}))
	return entry, nil
}

func (m *Manager) SIPCertificatePEM(host string) ([]byte, error) {
	cert, err := m.SIPServerCertificate(host)
	if err != nil {
		return nil, err
	}
	if cert == nil {
		return nil, os.ErrNotExist
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), nil
}
