package config

import "testing"

func TestGomonOrigins(t *testing.T) {
	var g GomonConfig
	if err := g.Validate(); err != nil {
		t.Fatal(err)
	}
	g.AllowNew = true
	if g.Validate() == nil {
		t.Fatal("missing pilot scope")
	}
	g.TenantID, g.DomainID, g.TokenEnv = "tenant", "domain", "GOMON_TEST"
	g.PublicURL = "https://meet.example.test"
	g.APIOrigins = []string{"https://first.example.test", "http://[::1]:8080"}
	if err := g.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, api := range []string{"", "http://first.example.test", "https://first.example.test/path", "https://first.example.test?", "https://user@first.example.test", "https://first.example.test#frag"} {
		g.APIOrigins = []string{api}
		if g.Validate() == nil {
			t.Fatalf("invalid API %q", api)
		}
	}
	g.APIOrigins = []string{"https://first.example.test"}
	g.PublicURL = "http://127.0.0.1:8000"
	if g.Validate() == nil {
		t.Fatal("insecure web origin")
	}
}
