// SPDX-License-Identifier: Apache-2.0
package gatewayctl

import (
	"strings"
	"testing"
)

func TestPINAndTargetBinding(t *testing.T) {
	roomID := "tms-" + strings.Repeat("b", 32)
	makePolicy := func() Policy {
		return Policy{ID: "sip1", Name: "Office", Protocol: "sip", Entry: "7900", Routes: []Route{{Number: "7001", Room: roomID, Enabled: true, Protected: true}}}
	}
	p := makePolicy()
	p.Routes[0].PIN = "047716"
	if p.Prepare(Policy{}) != nil || p.Routes[0].PIN != "" || p.Routes[0].Hash == "" {
		t.Fatal("PIN handling")
	}
	edit := makePolicy()
	edit.Routes[0].Hash = "caller supplied"
	if edit.Prepare(p) != nil || edit.Routes[0].Hash != p.Routes[0].Hash {
		t.Fatal("PIN lost on edit")
	}
	edit.Routes[0].Room = "tms-" + strings.Repeat("d", 32)
	if edit.Prepare(p) == nil {
		t.Fatal("moved PIN across meetings")
	}
	for _, bad := range []string{"abc@host;transport=tcp", "@pbx", "123@pbx\n", "123@pbx?foo", "user@pbx:8080", "123@a@b"} {
		update := makePolicy()
		update.Routes[0].Targets = []string{bad}
		if update.Prepare(p) == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}
func TestNeighborValidation(t *testing.T) {
	p := Policy{ID: "local", Name: "test", Protocol: "h323", Gatekeeper: true, Neighbors: []Neighbor{{ID: "north", Host: "10.10.1.1", Send: "258", Accept: "7"}}}
	if !p.Valid() {
		t.Fatal("valid neighbor")
	}
	for _, v := range []string{"0.0.0.0", "1.1.1.1", "hostname.test", "10.0.0.2\n[Gatekeeper::Main]"} {
		p.Neighbors[0].Host = v
		if p.Valid() {
			t.Fatal("unsafe neighbor")
		}
	}
	p.Neighbors[0].Host = "10.0.0.2"
	p.Neighbors[0].Send = "*"
	if p.Valid() {
		t.Fatal("unbounded prefix")
	}
}

func TestH323Targets(t *testing.T) {
	p := Policy{ID: "video", Protocol: "h323", Name: "H.323", Routes: []Route{
		{Number: "7002", Video: true, Room: "tms-" + strings.Repeat("a", 32), Targets: []string{"8201@10.1.2.3"}},
	}}
	if !p.Valid() {
		t.Fatal("valid terminal rejected")
	}
	p.Routes[0].Video = false
	if p.Valid() {
		t.Fatal("dial without video")
	}
	p.Routes[0].Video = true
	for _, target := range []string{"8201@8.8.8.8", "8201@example.com", "123@127.0.0.1:5068", "8201@169.254.169.254", "user@10.0.1.2", "8201@10.0.1.2\r\nVia:bad", "1234567890123456@10.1.1.2"} {
		p.Routes[0].Targets = []string{target}
		if p.Valid() {
			t.Errorf("accepted %q", target)
		}
	}
}
