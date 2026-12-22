package config

import "testing"

func TestSIPDialplanScope(t *testing.T) {
	makeConfig := func() SIPConfig {
		return SIPConfig{Enabled: true, Listen: "127.0.0.1:5060", Trunks: []SIPTrunkConfig{
			{Name: "city", Tenant: "office", Peer: "192.0.2.10:5060", MediaPorts: [2]uint16{18000, 18003}, CallerID: "+74951230000", Inbound: map[string]string{"+74951230000": "101"}},
			{Name: "city", Tenant: "other", Peer: "192.0.2.10:5060", MediaPorts: [2]uint16{18000, 18003}, CallerID: "+74951230001", Inbound: map[string]string{"+74951230001": "101"}},
		}, Dialplan: []SIPDialRule{{Tenant: "office", Trunk: "city", Prefix: "8495", Strip: 1, Prepend: "+7", Extensions: []string{"101"}}}}
	}
	cfg := makeConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if got, ok := cfg.Dialplan[0].Destination("101", "84954561234"); !ok || got != "+74954561234" {
		t.Fatalf("unexpected normalized destination %q", got)
	}
	if _, ok := cfg.Dialplan[0].Destination("102", "84954561234"); ok {
		t.Fatal("an unauthorized extension matched the outgoing rule")
	}
	cfg.Trunks[1].Inbound["+74951230000"] = "102"
	if err := cfg.Validate(); err == nil {
		t.Fatal("accepted the same DID for different organizations sharing a peer")
	}
	cfg = makeConfig()
	cfg.Dialplan[0].Tenant = "missing"
	if err := cfg.Validate(); err == nil {
		t.Fatal("accepted a rule pointing outside its organization")
	}
}

func TestSIPTransportAndRegistrarValidation(t *testing.T) {
	valid := func() SIPConfig {
		return SIPConfig{Enabled: true, Listen: "192.0.2.1:5060", TCPListen: "192.0.2.1:5060", DTLSListen: "192.0.2.1:5061",
			TLS: &SIPTLSConfig{Listen: "192.0.2.1:5061", Host: "sip.example.org"},
			Registrars: []SIPRegistrar{{Tenant: "office", Domain: "tms.example.org", Transport: "tcp",
				Peers: []string{"192.0.2.10:5060", "192.0.2.11:5060"}, SRVDomain: "tms.example.org",
				ReturnPeers: []string{"192.0.2.12:5060"}, SourceNetworks: []string{"192.0.2.0/24"},
				Lines: []SIPRegistrarLine{{Extension: "101", Username: "8101", PasswordEnv: "TAYGA_OFFICE_101", Prefixes: []string{"8", "+7"}}}}}}
	}
	if err := valid().Validate(); err != nil {
		t.Fatal(err)
	}
	for label, edit := range map[string]func(*SIPConfig){
		"plain and secure TCP share port":        func(c *SIPConfig) { c.TCPListen = c.TLS.Listen },
		"plain and secure UDP share port":        func(c *SIPConfig) { c.DTLSListen = c.Listen },
		"DTLS without certificate configuration": func(c *SIPConfig) { c.TLS = nil },
		"TCP disabled":                           func(c *SIPConfig) { c.TCPListen = "" },
		"route to self":                          func(c *SIPConfig) { c.Registrars[0].Peers[1] = c.Listen },
		"empty allowlist":                        func(c *SIPConfig) { c.Registrars[0].SourceNetworks = nil },
		"missing credentials":                    func(c *SIPConfig) { c.Registrars[0].Lines[0].PasswordEnv = "" },
		"duplicate extension":                    func(c *SIPConfig) { c.Registrars = append(c.Registrars, c.Registrars[0]) },
	} {
		cfg := valid()
		edit(&cfg)
		if cfg.Validate() == nil {
			t.Errorf("%s was accepted", label)
		}
	}
}
