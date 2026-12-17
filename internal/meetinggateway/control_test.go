// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/emiago/sipgo/sip"
	"github.com/google/uuid"
	"github.com/pion/rtp"
	"github.com/tayga/tms/internal/gatewayctl"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const adminPath = "/api/v1/admin/vks/gateways"

func gwAPI(t *testing.T, server *httptest.Server, token, method, path string, body any, code int) []byte {
	t.Helper()
	wire, e := json.Marshal(body)
	check(t, e)
	req, e := http.NewRequestWithContext(t.Context(), method, server.URL+path, bytes.NewReader(wire))
	check(t, e)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, e := server.Client().Do(req)
	check(t, e)
	defer res.Body.Close()
	buf, e := io.ReadAll(res.Body)
	check(t, e)
	if res.StatusCode != code {
		t.Fatalf("%s: expected %d, got %d: %.200s", path, code, res.StatusCode, buf)
	}
	return buf
}
func waitGateway(t *testing.T, f func() bool) {
	t.Helper()
	until := time.Now().Add(11 * time.Second)
	for time.Now().Before(until) {
		if f() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("gateway timeout")
}
func TestGatewayManagementDTMFAndDial(t *testing.T) {
	var web *httptest.Server
	var policy gatewayctl.Policy
	f := makeVideoRooms(t, 8, false, "", 1, func(w *httptest.Server, c *Config) {
		web = w
		policy = gatewayctl.Policy{ID: "pbx", Name: "Test SIP", Protocol: "sip", Enabled: true, Entry: "7900", Routes: []gatewayctl.Route{
			{Number: "7002", Room: c.Routes[1].Room, Enabled: true, Video: true, Targets: []string{"203@pbx.test"}, Protected: true, PIN: "019484"},
		}}
		payload := map[string]any{"policy": policy}
		gwAPI(t, w, os.Getenv("GATEWAY_TEST_B"), "PUT", adminPath, payload, 403)
		data := gwAPI(t, w, os.Getenv("GATEWAY_TEST_A"), "PUT", adminPath, payload, 200)
		var out struct{ Key string }
		check(t, json.Unmarshal(data, &out))
		if len(out.Key) != 52 {
			t.Fatal("missing enrollment key")
		}
		gwAPI(t, w, os.Getenv("GATEWAY_TEST_A"), "PUT", adminPath, payload, 409)
		data = gwAPI(t, w, os.Getenv("GATEWAY_TEST_A"), "GET", adminPath, nil, 200)
		for _, secret := range []string{"019484", "pin_hash", "digest", out.Key} {
			if bytes.Contains(data, []byte(secret)) {
				t.Fatal("secret in admin response")
			}
		}
		keyFile := filepath.Join(t.TempDir(), "control")
		check(t, os.WriteFile(keyFile, []byte(out.Key), 0600))
		c.Control = &Control{ID: "pbx", Protocol: "sip", KeyFile: keyFile}
	})[0]
	s := f.server
	waitGateway(t, func() bool { return s.control.current().Enabled })
	makePhone := func(ext string) *phone {
		return &phone{sip: f.peer, audio: loopback(t), target: f.gw.LocalAddr(), extension: ext, id: uuid.NewString()}
	}
	makePhone("7002").request(t, "INVITE", 404)
	bad := makePhone("7900")
	bad.requestSDP(t, "INVITE", 488, fmt.Sprintf("%sm=audio %d RTP/AVP 0\r\n", sipOffer, bad.audio.LocalAddr().(*net.UDPAddr).Port))
	owner := makePhone("7001")
	camera := loopback(t)
	media, e := s.negotiateSDP([]byte(fmt.Sprintf("%sm=audio %d RTP/AVP 0\r\nm=video %d RTP/AVP 96\r\na=rtpmap:96 VP8/90000\r\n", sipOffer, owner.audio.LocalAddr().(*net.UDPAddr).Port, camera.LocalAddr().(*net.UDPAddr).Port)), true)
	check(t, e)
	defer media.close()
	m, e := s.join(t.Context(), s.routes["7001"], media)
	check(t, e)
	defer m.leave()
	check(t, m.poll(t.Context()))
	participants := func() int { room, e := f.svc.Room(f.owner, f.id); check(t, e); return room.Participants }
	p := makePhone("7900")
	p.connect(t)
	var seq uint16
	codes := func(digits string) {
		for _, d := range digits {
			event := byte(strings.IndexRune("0123456789*#", d))
			ts := uint32(seq+1) * 320
			for range 3 {
				seq++
				sendPacket(t, p.audio, p.audioDest, seq, 101, ts, []byte{event, 0x88, 2, 128})
			}
		}
	}
	codes("7002#0000#")
	time.Sleep(500 * time.Millisecond)
	if participants() != 1 {
		t.Fatal("admitted bad PIN")
	}
	codes("7002#019484#")
	waitGateway(t, func() bool { return participants() == 2 })
	p.request(t, "BYE", 200)
	waitGateway(t, func() bool { return participants() == 1 })
	path := "/api/v1/vks/sfu/" + m.path + "/dial"
	auth := os.Getenv("GATEWAY_TEST_A")
	dial := map[string]string{"action": "dial", "gateway": "pbx", "number": "7002", "target": "203@pbx.test"}
	waitGateway(t, func() bool {
		return bytes.Contains(gwAPI(t, web, auth, "POST", path, map[string]string{"action": "list"}, 200), []byte("\"online\":true"))
	})
	gwAPI(t, web, os.Getenv("GATEWAY_TEST_B"), "POST", path, dial, 404)
	dial["target"] = "unlisted@other.test"
	gwAPI(t, web, auth, "POST", path, dial, 404)
	dial["target"] = "203@pbx.test"
	var call gatewayctl.Call
	check(t, json.Unmarshal(gwAPI(t, web, auth, "POST", path, dial, 202), &call))
	gwAPI(t, web, auth, "POST", path, dial, 409)
	read := func(method sip.RequestMethod) *sip.Request {
		t.Helper()
		check(t, f.peer.SetReadDeadline(time.Now().Add(10*time.Second)))
		var buf [8192]byte
		for {
			n, src, e := f.peer.ReadFromUDP(buf[:])
			check(t, e)
			if src.String() != f.gw.LocalAddr().String() {
				t.Fatal("unexpected trunk sender")
			}
			msg, e := sip.ParseMessage(buf[:n])
			check(t, e)
			if req, ok := msg.(*sip.Request); ok && req.Method == method {
				return req
			}
		}
	}
	invite := read(sip.INVITE)
	if invite.Recipient.User != "203" || invite.Recipient.Host != "pbx.test" {
		t.Fatal("wrong dial destination")
	}
	remote := loopback(t)
	remoteVideo := loopback(t)
	answer := sip.NewSDPResponseFromRequest(invite, []byte(fmt.Sprintf("%sm=audio %d RTP/AVP 0\r\nm=video %d RTP/AVP 96\r\na=rtpmap:96 VP8/90000\r\n", sipOffer, remote.LocalAddr().(*net.UDPAddr).Port, remoteVideo.LocalAddr().(*net.UDPAddr).Port)))
	answer.AppendHeader(sip.NewHeader("Contact", fmt.Sprintf("<sip:203@%s>", f.peer.LocalAddr())))
	_, e = f.peer.WriteTo([]byte(answer.String()), f.gw.LocalAddr())
	check(t, e)
	read(sip.ACK)
	waitGateway(t, func() bool { return participants() == 2 })
	check(t, remote.SetReadDeadline(time.Now().Add(5*time.Second)))
	var buf [2048]byte
	n, src, e := remote.ReadFromUDP(buf[:])
	check(t, e)
	if n < 172 || !strings.Contains(string(invite.Body()), fmt.Sprintf("m=audio %d ", src.Port)) {
		t.Fatal("missing gateway audio")
	}
	frame := []byte("\x10\x30\x01\x00\x9d\x01\x2a\x10\x00\x10\x00\x02\x40\x38\x25\xa4\x00\x03\x70\x00\xfe\xec\xb4\x00\x00")
	var videoSeq uint16
	waitGateway(t, func() bool {
		videoSeq++
		check(t, m.camera.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: videoSeq, Timestamp: uint32(videoSeq) * 9000, Marker: true}, Payload: frame}))
		check(t, remoteVideo.SetReadDeadline(time.Now().Add(80*time.Millisecond)))
		n, src, e := remoteVideo.ReadFromUDP(buf[:])
		if os.IsTimeout(e) {
			return false
		}
		check(t, e)
		var packet rtp.Packet
		check(t, packet.Unmarshal(buf[:n]))
		return packet.PayloadType == 96 && bytes.Equal(packet.Payload, frame) && strings.Contains(string(invite.Body()), fmt.Sprintf("m=video %d ", src.Port))
	})
	gwAPI(t, web, auth, "POST", path, map[string]string{"action": "stop", "gateway": "pbx", "number": "7002", "id": call.ID}, 200)
	bye := read(sip.BYE)
	_, e = f.peer.WriteTo([]byte(sip.NewResponseFromRequest(bye, 200, "OK", nil).String()), f.gw.LocalAddr())
	check(t, e)
	waitGateway(t, func() bool { return participants() == 1 })
	policy.Revision = 1
	policy.Routes[0].PIN = ""
	gwAPI(t, web, auth, "PUT", adminPath, map[string]any{"policy": policy, "rotate": true}, 200)
	waitGateway(t, func() bool { return !s.control.current().Enabled })
}
