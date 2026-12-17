// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"bytes"
	"encoding/hex"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/gatewayctl"
)

func TestGnuGKNeighbors(t *testing.T) {
	room := "tms-" + strings.Repeat("a", 32)
	g := GKConfig{Binary: os.Getenv("TAYGA_TEST_GNUGK"), Bind: "127.0.0.1", Signal: "127.0.0.1", Terminals: []string{"127.0.0.3"}}
	p := gatewayctl.Policy{ID: "LocalGK", Name: "Local", Enabled: true, Protocol: "h323", Gatekeeper: true,
		Routes:    []gatewayctl.Route{{Number: "7001", Room: room, Enabled: true}, {Number: "7011", Room: room, Enabled: false}},
		Neighbors: []gatewayctl.Neighbor{{ID: "RemoteGK", Host: "127.0.0.2", Send: "80", Accept: "70"}}}
	config := g.render(p)
	if !p.Valid() || !strings.Contains(config, "SendPrefixes=80\nAcceptPrefixes=70\n") || strings.Contains(config, "7011") || strings.Contains(config, "*=allow") {
		t.Fatal("invalid routing")
	}
	if g.Binary == "" {
		t.Skip("set TAYGA_TEST_GNUGK in a private Linux namespace to exercise RAS")
	}
	peer, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 2), Port: 1719})
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	var worker gatekeeper
	defer worker.close()
	if !worker.ensure(t.Context(), &g, p) {
		t.Fatal("GnuGk failed to start")
	}
	test := func(wire string, accepted bool) {
		t.Helper()
		// H.225 PER LocationRequest generated with H323Plus BuildLocationRequest,
		// replyAddress 127.0.0.2:1719. Check LCF/LRJ and H.225 call address.
		pkt, _ := hex.DecodeString(wire)
		if _, e := peer.WriteToUDP(pkt, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1719}); e != nil {
			t.Fatal(e)
		}
		var buf [1024]byte
		_ = peer.SetReadDeadline(time.Now().Add(4 * time.Second))
		n, addr, e := peer.ReadFromUDP(buf[:])
		if e != nil {
			t.Fatal(e)
		}
		t.Logf("response from %v: %x", addr, buf[:n])
		if n < 4 || addr.Port != 1719 || !addr.IP.Equal(net.IPv4(127, 0, 0, 1)) || buf[0]>>2 != map[bool]byte{true: 19, false: 20}[accepted] || accepted && !bytes.Contains(buf[:n], []byte{127, 0, 0, 1, 6, 184}) {
			t.Fatal("unexpected H.225 answer")
		}
	}
	test("4a00006a010180a334007f00000206b71e800201000100", true)
	test("4a00006b010180a344007f00000206b71e800201000100", false)
	p.Routes[0].Enabled = false
	p.Routes[1].Enabled = true
	if !worker.ensure(t.Context(), &g, p) {
		t.Fatal("reload failed")
	}
	test("4a00006b010180a344007f00000206b71e800201000100", true)
}
