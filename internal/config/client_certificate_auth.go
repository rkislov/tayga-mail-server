package config

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// ClientCertificateAuthConfig is supplied by the administrator in bootstrap YAML.
type ClientCertificateAuthConfig struct {
	Enabled        bool              `yaml:"enabled"`
	CAFile         string            `yaml:"ca_file"`
	IssuerCertFile string            `yaml:"issuer_cert_file,omitempty"`
	IssuerKeyFile  string            `yaml:"issuer_key_file,omitempty"`
	Bindings       map[string]string `yaml:"bindings"` // SHA-256 leaf fingerprint to stable user ID
}

func (cfg ClientCertificateAuthConfig) Validate(http HTTPConfig, cluster ClusterConfig) error {
	if !cfg.Enabled {
		return nil
	}
	if http.TLSListen == "" || strings.TrimSpace(cfg.CAFile) == "" {
		return fmt.Errorf("client_certificate_auth requires http.tls_listen and ca_file")
	}
	if cluster.Role != "" {
		return fmt.Errorf("client_certificate_auth requires Tayga to terminate public HTTPS directly outside dynamic cluster mode")
	}
	if (cfg.IssuerCertFile == "") != (cfg.IssuerKeyFile == "") {
		return fmt.Errorf("client_certificate_auth requires both issuer_cert_file and issuer_key_file for certificate issuance")
	}
	for fingerprint, userID := range cfg.Bindings {
		raw, err := hex.DecodeString(fingerprint)
		if err != nil || len(raw) != sha256.Size || fingerprint != strings.ToLower(fingerprint) {
			return fmt.Errorf("client_certificate_auth.bindings requires lowercase hexadecimal SHA-256 fingerprints")
		}
		id, err := uuid.Parse(userID)
		if err != nil || id == uuid.Nil || id.String() != userID {
			return fmt.Errorf("client_certificate_auth.bindings requires canonical account UUIDs")
		}
	}
	return nil
}
