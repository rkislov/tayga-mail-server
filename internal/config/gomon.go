package config

import (
	"fmt"
	"net/url"
	"strings"
)

// Gomon is a secondary provider. Disabling creation keeps existing links
// routable. Removing the pilot configuration disables access altogether.
type GomonConfig struct {
	DefaultForWeb bool     `yaml:"default_for_web"`
	Cascade       bool     `yaml:"cascade"`
	SSO           bool     `yaml:"sso"`
	AllowNew      bool     `yaml:"allow_new"`
	TenantID      string   `yaml:"tenant_id"`
	DomainID      string   `yaml:"domain_id"`
	APIOrigins    []string `yaml:"api_origins"`
	PublicURL     string   `yaml:"public_url"`
	TokenEnv      string   `yaml:"token_env"`
}

func (g GomonConfig) Capacity() int {
	if g.Cascade {
		return 500
	}
	return 20
}

func (g GomonConfig) Validate() error {
	if !g.DefaultForWeb && !g.Cascade && !g.SSO && !g.AllowNew && g.TenantID == "" && g.DomainID == "" && len(g.APIOrigins) == 0 && g.PublicURL == "" && g.TokenEnv == "" {
		return nil
	}
	if g.TenantID == "" || g.DomainID == "" || g.TokenEnv == "" || len(g.APIOrigins) < 1 || len(g.APIOrigins) > 4 {
		return fmt.Errorf("vks.gomon requires tenant_id, domain_id, token_env, public_url and 1-4 api_origins")
	}
	for i, v := range append([]string{g.PublicURL}, g.APIOrigins...) {
		u, err := url.Parse(v)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.Opaque != "" || u.ForceQuery || u.RawQuery != "" || strings.Contains(v, "#") {
			return fmt.Errorf("invalid vks.gomon origin")
		}
		if u.Scheme != "https" && !(i > 0 && u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1")) {
			return fmt.Errorf("vks.gomon requires HTTPS except for a loopback API")
		}
	}
	return nil
}
