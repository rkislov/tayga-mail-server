// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"context"
	"encoding/pem"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/google/uuid"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/httpapi"
	"github.com/tayga/tms/internal/mediaserver"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/vks"
	"github.com/zaf/g711"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func loopback(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	check(t, err)
	t.Cleanup(func() { c.Close() })
	return c
}

const sipOffer = "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=call\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\n"

type phone struct {
	sip, audio, video    *net.UDPConn
	target               net.Addr
	to, id, extension    string
	pt                   uint8
	audioDest, videoDest *net.UDPAddr
}

func (p *phone) request(t *testing.T, method string, expected int) *sip.Response {
	t.Helper()
	return p.requestSDP(t, method, expected, "")
}

func (p *phone) requestSDP(t *testing.T, method string, expected int, offer string) *sip.Response {
	t.Helper()
	body := ""
	seq := 1
	if method == "INVITE" {
		body = fmt.Sprintf("%sm=audio %d RTP/AVP %d 101\r\na=rtpmap:101 telephone-event/8000\r\n", sipOffer, p.audio.LocalAddr().(*net.UDPAddr).Port, p.pt)
		if p.video != nil {
			body += fmt.Sprintf("m=video %d RTP/AVP 97\r\na=rtpmap:97 VP8/90000\r\n", p.video.LocalAddr().(*net.UDPAddr).Port)
		}
		if offer != "" {
			body = offer
		}
		p.to = fmt.Sprintf("<sip:%s@%s>", p.extension, p.target)
	}
	if method == "BYE" {
		seq = 2
	}
	wire := fmt.Sprintf("%s sip:%s@%s SIP/2.0\r\nVia: SIP/2.0/UDP %s;branch=z9hG4bK%s;rport\r\nMax-Forwards: 70\r\nFrom: <sip:caller@%s>;tag=test-%s\r\nTo: %s\r\nCall-ID: %s\r\nCSeq: %d %s\r\nContact: <sip:caller@%s>\r\nContent-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s",
		method, p.extension, p.target, p.sip.LocalAddr(), uuid.NewString(), p.sip.LocalAddr(), p.id, p.to, p.id, seq, method, p.sip.LocalAddr(), len(body), body)
	_, err := p.sip.WriteTo([]byte(wire), p.target)
	check(t, err)
	if method == "ACK" {
		return nil
	}
	check(t, p.sip.SetReadDeadline(time.Now().Add(20*time.Second)))
	var buf [4096]byte
	for {
		n, _, err := p.sip.ReadFrom(buf[:])
		check(t, err)
		msg, err := sip.ParseMessage(buf[:n])
		check(t, err)
		res, ok := msg.(*sip.Response)
		if !ok {
			t.Fatalf("unexpected SIP %T", msg)
		}
		if res.CallID().Value() != p.id || res.CSeq().MethodName.String() != method || res.StatusCode < 200 {
			continue
		}
		if res.StatusCode != expected {
			t.Fatalf("%s to %s: got %d, want %d", method, p.extension, res.StatusCode, expected)
		}
		return res
	}
}

func (p *phone) connect(t *testing.T) {
	t.Helper()
	res := p.request(t, "INVITE", 200)
	p.to = res.To().Value()
	var answer sdp.SessionDescription
	check(t, answer.Unmarshal(res.Body()))
	if len(answer.MediaDescriptions) != 2 && p.video != nil || p.video == nil && len(answer.MediaDescriptions) != 1 {
		t.Fatal("missing media")
	}
	addr := func(i int) *net.UDPAddr {
		port := answer.MediaDescriptions[i].MediaName.Port.Value
		if port < 1024 {
			t.Fatalf("channel %d rejected", i)
		}
		return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
	}
	p.audioDest = addr(0)
	if p.video != nil {
		p.videoDest = addr(1)
	}
	p.request(t, "ACK", 0)
}

func tone(pt uint8, hz float64) []byte {
	b := make([]byte, frameSamples)
	for i := range b {
		x := int16(12000 * math.Sin(float64(i)*2*math.Pi*hz/8000))
		if pt == 8 {
			b[i] = g711.EncodeAlawFrame(x)
		} else {
			b[i] = g711.EncodeUlawFrame(x)
		}
	}
	return b
}

func level(pt uint8, hz float64, data []byte) float64 {
	var x, y float64
	for i, b := range data {
		sample := g711.DecodeUlawFrame(b)
		if pt == 8 {
			sample = g711.DecodeAlawFrame(b)
		}
		sn, cs := math.Sincos(float64(i) * 2 * math.Pi * hz / 8000)
		x += float64(sample) * sn
		y += float64(sample) * cs
	}
	return math.Hypot(x, y) / frameSamples
}

func sendPacket(t *testing.T, c *net.UDPConn, dst *net.UDPAddr, seq uint16, pt uint8, ts uint32, data []byte) {
	t.Helper()
	packet := rtp.Packet{Header: rtp.Header{Version: 2, Marker: true, PayloadType: pt, SSRC: 512 + uint32(pt), SequenceNumber: seq, Timestamp: ts}, Payload: data}
	raw, err := packet.Marshal()
	check(t, err)
	_, err = c.WriteToUDP(raw, dst)
	check(t, err)
}

// Both SIP terminals cross an actual UDP trunk, HTTPS admission, ICE, DTLS,
// SRTP and the local SFU. A reflected tone or video packet must fail.
func TestSIPMeeting(t *testing.T) {
	t.Run("per-sender", func(t *testing.T) { exerciseCalls(t, 6) })
	t.Run("server-mix", func(t *testing.T) { exerciseCalls(t, 25) })
}

type fixture struct {
	server       *Server
	svc          *meetings.Service
	owner, guest meetings.Account
	id, source   string
	gw, peer     *net.UDPConn
}

func makeFixture(t *testing.T, capacity int, external bool) fixture {
	t.Helper()
	return makeVideoFixture(t, capacity, external, "")
}
func makeVideoFixture(t *testing.T, capacity int, external bool, ffmpeg string) fixture {
	t.Helper()
	return makeVideoRooms(t, capacity, external, ffmpeg, 1)[0]
}
func makeVideoRooms(t *testing.T, capacity int, external bool, ffmpeg string, count int, managed ...func(*httptest.Server, *Config)) []fixture {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.SQLite.Path = filepath.Join(dir, "db")
	cfg.FlowSync.Enabled = false
	cfg.VKS.Enabled = true
	cfg.VKS.Provider = string(vks.ProviderSFU)
	cfg.HTTP.PublicURL = "https://mail.example.test"
	st, err := storage.Open(ctx, cfg.Storage)
	check(t, err)
	t.Cleanup(func() { st.Close() })
	layer := auth.NewLayer(st, cfg.LDAP, cfg.MFA, cfg.OIDC)
	tenant, err := st.CreateTenant(ctx, "Meeting gateway")
	check(t, err)
	domain, err := st.CreateDomain(ctx, tenant.ID, "example.test")
	check(t, err)
	user := func(name, env string) *storage.User {
		u, err := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: name + "@example.test", LocalPart: name, Enabled: true, Roles: storage.RoleUser, AuthSource: "local"})
		check(t, err)
		pair, err := layer.Tokens.IssueTokens(ctx, u.ID)
		check(t, err)
		t.Setenv(env, pair.AccessToken)
		return u
	}
	owner := user("owner", "GATEWAY_TEST_A")
	guest := user("gateway", "GATEWAY_TEST_B")
	user("outsider", "GATEWAY_TEST_C")
	var rooms []fixture
	var routes []Route
	for i := 0; i < count; i++ {
		a, b := "GATEWAY_TEST_A", "GATEWAY_TEST_B"
		host, other := owner, guest
		if count > 2 && i > 0 {
			a += fmt.Sprint(i)
			b += fmt.Sprint(i)
			host, other = user(fmt.Sprint("owner", i), a), user(fmt.Sprint("guest", i), b)
		}
		room, err := (vks.Meetings{Store: st, Policy: vks.Effective{Enabled: true, Provider: vks.ProviderSFU}}).Create(ctx, host, "Gateway", []string{other.ID})
		check(t, err)
		prefix := fmt.Sprint(700 + i)
		rooms = append(rooms, fixture{owner: meetings.Account{TenantID: tenant.ID, UserID: host.ID}, guest: meetings.Account{TenantID: tenant.ID, UserID: other.ID}, id: uuid.MustParse(strings.TrimPrefix(room.Room, "tms-")).String(), source: prefix + "2"})
		routes = append(routes,
			Route{Number: prefix + "1", Room: room.Room, TokenEnv: a, Video: true},
			Route{Number: prefix + "2", Room: room.Room, TokenEnv: b, Video: true},
			Route{Number: prefix + "3", Room: room.Room, TokenEnv: "GATEWAY_TEST_C"})
	}
	const key = "test-only-private-media-token-for-gateway"
	t.Setenv("SIP_TEST_MEDIA_TOKEN", key)
	node, err := mediaserver.Start(ctx, mediaserver.Options{Listen: "127.0.0.1:0", Token: key, Capacity: max(25, capacity*count)})
	check(t, err)
	t.Cleanup(node.Close)
	ep := httptest.NewTLSServer(node)
	t.Cleanup(ep.Close)
	ca := filepath.Join(dir, "ca.pem")
	check(t, os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ep.Certificate().Raw}), 0600))
	cfg.Meetings = config.MeetingsConfig{MediaTokenEnv: "SIP_TEST_MEDIA_TOKEN", MediaCAFile: ca, Nodes: []config.MeetingNodeConfig{{URL: ep.URL, Capacity: max(25, capacity*count)}}, RoomCapacity: capacity}
	svc, err := meetings.Start(ctx, cfg.Meetings)
	check(t, err)
	t.Cleanup(svc.Close)
	if len(managed) > 0 {
		cfg.HTTP.Admins = []string{"owner@example.test"}
	}
	api := httpapi.New(cfg, slog.Default(), st, layer, nil, nil, nil)
	api.SetMeetings(svc)
	web := httptest.NewTLSServer(api.Handler())
	t.Cleanup(web.Close)
	var gw, peer *net.UDPConn
	var trusted string
	if external {
		gw, err = net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 5068})
		check(t, err)
		t.Cleanup(func() { gw.Close() })
		trusted = "127.0.0.1:5070"
	} else {
		gw, peer = loopback(t), loopback(t)
		trusted = peer.LocalAddr().String()
	}
	gc := Config{FFmpeg: ffmpeg, Listen: gw.LocalAddr().String(), TrustedPeer: trusted, Origin: web.URL, CAFile: ca, Routes: routes}
	for _, setup := range managed {
		setup(web, &gc)
	}
	server, err := New(gc)
	check(t, err)
	done := make(chan error, 1)
	go func() { done <- server.serve(ctx, gw) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	for i := range rooms {
		f := &rooms[i]
		f.server, f.svc, f.gw, f.peer = server, svc, gw, peer
	}
	return rooms
}
func exerciseCalls(t *testing.T, capacity int) {
	f := makeFixture(t, capacity, false)
	gw, peer := f.gw, f.peer
	newPhone := func(ext string, pt uint8) *phone {
		return &phone{sip: peer, audio: loopback(t), video: loopback(t), target: gw.LocalAddr(), extension: ext, id: uuid.NewString(), pt: pt}
	}
	newPhone("7999", 8).request(t, "INVITE", 404)
	newPhone("7003", 0).request(t, "INVITE", 480)
	calls := [2]*phone{newPhone("7001", 0), newPhone("7002", 8)}
	for _, p := range calls {
		p.connect(t)
	}
	newPhone("7001", 8).request(t, "INVITE", 486)

	// VP8 16x16 keyframes at two different levels, as in windows_pilot_test.
	frames := [2]string{"\x10\x30\x01\x00\x9d\x01\x2a\x10\x00\x10\x00\x02\x40\x38\x25\xa4\x00\x03\x70\x00\xfe\xec\xb4\x00\x00", "\x10\x30\x01\x00\x9d\x01\x2a\x10\x00\x10\x00\x02\x40\x38\x25\xa4\x00\x03\x70\x00\xfe\xf2\xc2\x00\x00"}
	hz := [2]float64{500, 1300}
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for seq := uint16(1); seq <= 160; seq++ {
		<-ticker.C
		for i, p := range calls {
			sendPacket(t, p.audio, p.audioDest, seq, p.pt, uint32(seq)*160, tone(p.pt, hz[i]))
			if seq%5 == 0 {
				sendPacket(t, p.video, p.videoDest, seq/5, 97, uint32(seq)*1800, []byte(frames[i]))
			}
		}
	}
	for i, p := range calls {
		count := func(c *net.UDPConn, src *net.UDPAddr, match func(*rtp.Packet) bool) int {
			check(t, c.SetReadDeadline(time.Now().Add(100*time.Millisecond)))
			var buf [2048]byte
			found := 0
			for {
				n, addr, err := c.ReadFromUDP(buf[:])
				if os.IsTimeout(err) {
					return found
				}
				check(t, err)
				var pack rtp.Packet
				check(t, pack.Unmarshal(buf[:n]))
				if pack.Version != 2 || addr.String() != src.String() {
					t.Fatal("unexpected media source")
				}
				if match(&pack) {
					found++
				}
			}
		}
		audio := count(p.audio, p.audioDest, func(pack *rtp.Packet) bool {
			return pack.PayloadType == p.pt && len(pack.Payload) == frameSamples && level(p.pt, hz[1-i], pack.Payload) > 1000 && level(p.pt, hz[i], pack.Payload) < 500
		})
		video := count(p.video, p.videoDest, func(pack *rtp.Packet) bool {
			return pack.PayloadType == 97 && string(pack.Payload) == frames[1-i]
		})
		t.Logf("%s PT %d received %d verified remote tone packets and %d verified remote VP8 frames", p.extension, p.pt, audio, video)
		if audio < 20 || video < 3 {
			t.Error("remote SIP media missing")
		}
		p.request(t, "BYE", 200)
	}

	for end := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		current, err := f.svc.Room(f.owner, f.id)
		check(t, err)
		if current.Participants == 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("%d participants left after BYE", current.Participants)
		}
	}
}

func TestAudioOnlyRevoked(t *testing.T) {
	f := makeFixture(t, 6, false)
	p := &phone{sip: f.peer, audio: loopback(t), target: f.gw.LocalAddr(), extension: "7001", id: uuid.NewString(), pt: 8}
	p.connect(t)
	var buf [4096]byte
	check(t, p.audio.SetReadDeadline(time.Now().Add(2*time.Second)))
	_, _, err := p.audio.ReadFromUDP(buf[:])
	check(t, err)
	// A failed authorization check on the next state poll must close the call.
	saved := os.Getenv("GATEWAY_TEST_A")
	t.Setenv("GATEWAY_TEST_A", strings.Repeat("x", 24))
	check(t, p.sip.SetReadDeadline(time.Now().Add(4*time.Second)))
	n, from, err := p.sip.ReadFromUDP(buf[:])
	check(t, err)
	msg, err := sip.ParseMessage(buf[:n])
	check(t, err)
	bye, ok := msg.(*sip.Request)
	if !ok || bye.Method != sip.BYE || bye.CallID().Value() != p.id || from.String() != p.target.String() {
		t.Fatal("missing BYE for revoked access")
	}
	t.Setenv("GATEWAY_TEST_A", saved)
	res := sip.NewResponseFromRequest(bye, 200, "OK", nil)
	_, err = p.sip.WriteToUDP([]byte(res.String()), from)
	check(t, err)
	for end := time.Now().Add(1500 * time.Millisecond); ; time.Sleep(10 * time.Millisecond) {
		current, err := f.svc.Room(f.owner, f.id)
		check(t, err)
		if current.Participants == 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("gateway did not complete BYE and leave")
		}
	}
}
