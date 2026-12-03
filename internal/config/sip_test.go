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
