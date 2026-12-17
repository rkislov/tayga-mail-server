package config

import (
	"path/filepath"
	"testing"
)

func TestCorporateConfig(t *testing.T) {
	for _, test := range []string{"valid", "downgrade", "access", "badfilter", "unsafe", "domain", "http", "duplicate"} {
		t.Run(test, func(t *testing.T) {
			c := Default()
			domain := "corp.test"
			dc := LDAPDomainConfig{Enabled: true, URL: "ldaps://primary.corp.test", BackupURLs: []string{"ldaps://backup.corp.test"}, Filter: "(mail={email})", BaseDN: "dc=corp,dc=test", AccessFilter: "(&(objectClass=user)(!(userAccountControl:1.2.840.113556.1.4.803:=2)))"}
			p := CorporateDomain{Host: "tayga.corp.test", Realm: "CORP.TEST", Keytab: filepath.Join(t.TempDir(), "service.keytab")}
			switch test {
			case "downgrade":
				dc.BackupURLs[0] = "ldap://backup.corp.test"
			case "access":
				dc.AccessFilter = ""
			case "badfilter":
				dc.AccessFilter = "(!"
			case "unsafe":
				p.Host = "a@b"
			case "domain":
				domain = "../corp.test"
			case "http":
				c.HTTP.PublicURL = "http://tayga.corp.test"
			}
			c.LDAP.Domains = map[string]LDAPDomainConfig{domain: dc}
			c.Corporate = map[string]CorporateDomain{domain: p}
			if test == "duplicate" {
				c.LDAP.Domains["other.test"] = dc
				c.Corporate["other.test"] = p
			}
			if err := c.Validate(); (err == nil) != (test == "valid") {
				t.Fatal("validation", err)
			}
		})
	}
}
