// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestConfig(t *testing.T) {
	dir := t.TempDir()
	path, tokenFile := filepath.Join(dir, "gateway.json"), filepath.Join(dir, "token")
	t.Setenv("TEST_GATEWAY_ACCESS", strings.Repeat("x", 20))
	room := "tms-" + strings.Repeat("f", 32)
	raw := fmt.Sprintf("{\"listen\":\"127.0.0.1:5068\",\"trusted_peer\":\"127.0.0.1:5070\",\"origin\":\"https://mail.example.test\",\"routes\":[{\"number\":\"7001\",\"room\":%q,\"token_env\":\"TEST_GATEWAY_ACCESS\"}]}", room)
	check(t, os.WriteFile(path, []byte(raw), 0600))
	cfg, err := ReadConfig(path)
	check(t, err)
	for _, bad := range []string{
		strings.Replace(raw, "https", "http", 1),
		strings.Replace(raw, "127.0.0.1", "0.0.0.0", 1),
		strings.Replace(raw, "5070", "5068", 1),
		strings.Replace(raw, "127.0.0.1:5070", "203.0.113.1:5070", 1),
		strings.Replace(raw, "7001", "*", 1),
		strings.Replace(raw, room, "../join", 1),
		strings.Replace(raw, "TEST_GATEWAY_ACCESS", "MISSING-ACCESS", 1),
		strings.Replace(raw, "token_env", "token", 1),
		strings.Replace(raw, "{", "{\"hd_ports\":51,", 1),
		strings.Replace(raw, "{", "{\"hd_ports\":-1,", 1),
		raw + "{}",
	} {
		check(t, os.WriteFile(path, []byte(bad), 0600))
		if _, err := ReadConfig(path); err == nil {
			t.Fatal("invalid configuration accepted")
		}
	}
	route := cfg.Routes[0]
	cfg.Routes = append(cfg.Routes, route)
	if cfg.validate() == nil {
		t.Fatal("accepted duplicate extension")
	}
	route.TokenFile, route.TokenEnv = tokenFile, ""
	check(t, os.WriteFile(tokenFile, []byte(strings.Repeat("a", 30)+"\n"), 0600))
	first, err := route.token()
	check(t, err)
	check(t, os.WriteFile(tokenFile+".next", []byte(strings.Repeat("b", 30)), 0600))
	check(t, os.Rename(tokenFile+".next", tokenFile))
	next, err := route.token()
	check(t, err)
	if next == first {
		t.Fatal("token was not refreshed")
	}
	check(t, os.Chmod(tokenFile, 0644))
	if _, err := route.token(); err == nil {
		t.Fatal("read public token file")
	}
	check(t, os.Chmod(tokenFile, 0600))
	check(t, os.Symlink(tokenFile, tokenFile+".link"))
	route.TokenFile += ".link"
	if _, err := route.token(); err == nil {
		t.Fatal("read token through symlink")
	}
}

func TestTrunkSource(t *testing.T) {
	server, peer, other := loopback(t), loopback(t), loopback(t)
	trunk := privateTrunk{server, netip.MustParseAddrPort(peer.LocalAddr().String())}
	_, err := other.WriteTo([]byte("reject"), server.LocalAddr())
	check(t, err)
	_, err = peer.WriteTo([]byte("accept"), server.LocalAddr())
	check(t, err)
	check(t, trunk.SetReadDeadline(time.Now().Add(time.Second)))
	var buf [64]byte
	n, src, err := trunk.ReadFrom(buf[:])
	check(t, err)
	if src.String() != peer.LocalAddr().String() || string(buf[:n]) != "accept" {
		t.Fatal("accepted unknown SIP source")
	}
	if _, err = trunk.WriteTo([]byte("deny"), other.LocalAddr()); err == nil {
		t.Fatal("accepted another SIP destination")
	}
}

func TestSDP(t *testing.T) {
	s := Server{listen: netip.MustParseAddrPort("127.0.0.1:5068"), peer: netip.MustParseAddrPort("127.0.0.1:5070")}
	const audio = "m=audio 23000 RTP/AVP 8 0 101\r\na=rtpmap:8 PCMA/8000\r\na=rtpmap:0 PCMU/8000\r\na=rtpmap:101 telephone-event/8000\r\na=ptime:20\r\n"
	const camera = "m=video 23002 RTP/AVP 101\r\na=rtpmap:101 VP8/90000\r\n"
	m, err := s.negotiateSDP([]byte(sipOffer+audio), false)
	check(t, err)
	m.close()
	if m.audio.payload != 8 || m.video != nil || !strings.Contains(string(m.answer), "a=rtpmap:8 PCMA/8000") {
		t.Fatal("failed to negotiate G.711")
	}
	for _, offer := range []string{
		sipOffer + audio + camera,
		sipOffer + audio + strings.Replace(camera, "VP8", "H264", 1),
	} {
		m, err := s.negotiateSDP([]byte(offer), strings.Contains(offer, "H264"))
		check(t, err)
		m.close()
		if m.video != nil || !strings.Contains(string(m.answer), "m=video 0 RTP/AVP 101") {
			t.Fatal("unsupported video profile accepted")
		}
	}
	for _, bad := range []string{
		sipOffer + camera,
		strings.ReplaceAll(sipOffer, "127.0.0.1", "127.0.0.2") + audio,
		sipOffer + audio + "c=IN IP4 127.0.0.2\r\n",
		sipOffer + strings.Replace(audio, "23000", "5070", 1),
		sipOffer + strings.Replace(audio, "23000", "53", 1),
		sipOffer + strings.Replace(audio, "23000", "0", 1),
		sipOffer + strings.Replace(audio, "RTP/AVP", "RTP/SAVP", 1),
		sipOffer + "m=audio 23000 RTP/AVP 8\r\na=rtpmap:8 opus/48000/2\r\n",
		sipOffer + audio + "a=inactive\r\n",
		sipOffer + audio + strings.Replace(camera, "23002", "23000", 1),
	} {
		if m, err := s.negotiateSDP([]byte(bad), true); err == nil {
			m.close()
			t.Errorf("accepted incompatible SDP %q", bad)
		}
	}
}
