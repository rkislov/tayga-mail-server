package sipserver

import (
	"context"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestWebPhoneThroughNamedTrunks(t *testing.T) {
	ctx := t.Context()
	store, err := storage.Open(ctx, config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "web.db")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	testWebPhoneThroughNamedTrunks(t, store)
}

func TestWebPhoneThroughNamedTrunksPostgres(t *testing.T) {
	store, _ := postgresfixture.Open(t)
	testWebPhoneThroughNamedTrunks(t, store)
}

func testWebPhoneThroughNamedTrunks(t *testing.T, store storage.Driver) {
	t.Helper()
	ctx := t.Context()
	tenant, err := store.CreateTenant(ctx, "office")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := store.CreateDomain(ctx, tenant.ID, "office.test")
	if err != nil {
		t.Fatal(err)
	}
	user, err := store.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: "browser@office.test", LocalPart: "browser", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = Provision(ctx, store, user, "101"); err != nil {
		t.Fatal(err)
	}
	operator, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { operator.Close() })
	ports := uint16((min(operator.LocalAddr().(*net.UDPAddr).Port, 65500) - 12) / 2 * 2)
	const incomingDID = "+74951230001"
	const outgoingCID = "+74951230002"
	cfg := config.SIPConfig{Listen: "127.0.0.1:0", WebRTC: &config.SIPWebRTCConfig{Listen: "127.0.0.1:0"},
		Trunks: []config.SIPTrunkConfig{
			{Name: "incoming", Tenant: "office", Peer: operator.LocalAddr().String(), MediaPorts: [2]uint16{ports, ports + 31}, Inbound: map[string]string{incomingDID: "101"}},
			{Name: "city", Tenant: "office", Peer: operator.LocalAddr().String(), MediaPorts: [2]uint16{ports, ports + 31}, CallerID: outgoingCID},
		},
		Dialplan: []config.SIPDialRule{{Tenant: "office", Trunk: "city", Prefix: "8495", Strip: 1, Prepend: "+7", Extensions: []string{"101"}}},
	}
	s, err := Start(ctx, cfg, "sip.test", store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	carrier := newPhone(t, s, "+74954561234", "", "")
	carrier.conn = operator
	carrierOffer := strings.Replace(carrier.sound(), "RTP/AVP 0", "RTP/AVP 8", 1)
	contact := "<sip:" + carrier.number + "@" + operator.LocalAddr().String() + ">"
	web := func(req WebRequest) WebState {
		t.Helper()
		result, err := s.WebPhone(ctx, user, req)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	session := web(WebRequest{Action: "start"}).Session
	if status := web(WebRequest{Action: "status"}); !status.WebRegistered || status.SIPRegistered || status.Session != "" || status.Call != nil {
		t.Fatal("web registration must be visible without sharing session data or implying a SIP device")
	}
	if session == "" {
		t.Fatal("web phone did not start")
	}
	if _, err = s.WebPhone(ctx, user, WebRequest{Action: "start"}); err != ErrWebConflict {
		t.Fatalf("duplicate browser: %v", err)
	}
	if _, err = s.WebPhone(ctx, user, WebRequest{Action: "status", Session: "wrong-ticket"}); err != ErrWebUnavailable {
		t.Fatalf("foreign web session: %v", err)
	}
	waitFor := func(state string) WebCallState {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			v := web(WebRequest{Action: "status", Session: session})
			if v.Call != nil && v.Call.State == state {
				return *v.Call
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("expected web state %s, got %+v", state, web(WebRequest{Action: "status", Session: session}).Call)
		return WebCallState{}
	}

	first := newWebTestPeer(t)
	outgoing := web(WebRequest{Action: "dial", Session: session, Number: "84954561234", Offer: first.offer})
	first.accept(t, outgoing.Answer)
	inv := carrier.request(sip.INVITE)
	if inv.Recipient.User != carrier.number || inv.From().Address.User != outgoingCID || inv.GetHeader(webSIPHeader) != nil {
		t.Fatalf("dial plan selected an incorrect number or identity: %s %s", inv.Recipient.String(), inv.From().Address.String())
	}
	carrier.send(reply(inv, 200, "OK", contact, carrierOffer))
	carrier.request(sip.ACK)
	active := waitFor("active")
	if active.VideoRoom != "" {
		t.Fatal("carrier audio call offered a private video room")
	}
	assertWebAudio(t, first, carrier, inv.Body())
	web(WebRequest{Action: "hangup", Session: session, CallID: active.ID})
	carrier.send(reply(carrier.request(sip.BYE), 200, "OK", "", ""))
	waitFor("ended")
	waitForTrunkHistory(t, store, user, 1)

	in := carrier.start(sip.INVITE, "sip:"+incomingDID+"@"+s.addr.String(), contact, []byte(carrierOffer))
	in.AppendHeader(sip.NewHeader(webVideoPeerHeader, storage.NewID()+";"+user.ID))
	carrier.send(in)
	carrier.response(180)
	ringing := waitFor("ringing")
	if ringing.Direction != "inbound" || ringing.Number != carrier.number || ringing.VideoRoom != "" {
		t.Fatalf("incoming browser state %+v", ringing)
	}
	second := newWebTestPeer(t)
	answer := web(WebRequest{Action: "answer", Session: session, CallID: ringing.ID, Offer: second.offer})
	second.accept(t, answer.Answer)
	connected := carrier.response(200)
	carrier.send(carrier.dialogRequest(sip.ACK, in, connected, true))
	waitFor("active")
	assertWebAudio(t, second, carrier, connected.Body())
	carrier.send(carrier.dialogRequest(sip.BYE, in, connected, true))
	carrier.response(200)
	waitFor("ended")
	seen := map[string]bool{}
	for _, call := range waitForTrunkHistory(t, store, user, 2) {
		seen[call.Trunk] = true
	}
	if !seen["incoming"] || !seen["city"] {
		t.Fatalf("missing named trunks in history %v", seen)
	}

	colleague, err := store.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: "colleague@office.test", LocalPart: "colleague", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = Provision(ctx, store, colleague, "102"); err != nil {
		t.Fatal(err)
	}
	newPhone, err := s.WebPhone(ctx, colleague, WebRequest{Action: "start"})
	if err != nil {
		t.Fatal(err)
	}
	third := newWebTestPeer(t)
	local := web(WebRequest{Action: "dial", Session: session, Number: "102", Offer: third.offer})
	third.accept(t, local.Answer)
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		peer, err := s.WebPhone(ctx, colleague, WebRequest{Action: "status", Session: newPhone.Session})
		if err != nil {
			t.Fatal(err)
		}
		if peer.Call != nil && peer.Call.State == "ringing" {
			callee := newWebTestPeer(t)
			answered, err := s.WebPhone(ctx, colleague, WebRequest{Action: "answer", Session: newPhone.Session, CallID: peer.Call.ID, Offer: callee.offer})
			if err != nil {
				t.Fatal(err)
			}
			callee.accept(t, answered.Answer)
			active := waitFor("active")
			peer, err = s.WebPhone(ctx, colleague, WebRequest{Action: "status", Session: newPhone.Session})
			if err != nil || peer.Call == nil || active.VideoRoom == "" || active.VideoRoom != peer.Call.VideoRoom ||
				active.VideoPeer != colleague.ID || peer.Call.VideoPeer != user.ID {
				t.Fatalf("the two web phones must have the same room and each other's authenticated account: %v", err)
			}
			web(WebRequest{Action: "hangup", Session: session, CallID: active.ID})
			waitFor("ended")
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("an idle browser must receive calls on the first INVITE")
}

type webTestPeer struct {
	pc      *webrtc.PeerConnection
	track   *webrtc.TrackLocalStaticRTP
	offer   string
	packets chan *rtp.Packet
}

func newWebTestPeer(t *testing.T) *webTestPeer {
	t.Helper()
	return newWebCodecPeer(t, webCodec)
}
func newWebCodecPeer(t *testing.T, codec webrtc.RTPCodecCapability) *webTestPeer {
	t.Helper()
	var settings webrtc.SettingEngine
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(settings)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	track, err := webrtc.NewTrackLocalStaticRTP(codec, "audio", "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pc.AddTrack(track); err != nil {
		t.Fatal(err)
	}
	p := &webTestPeer{pc: pc, track: track, packets: make(chan *rtp.Packet, 2)}
	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if pkt, _, err := track.ReadRTP(); err == nil {
			p.packets <- pkt
		}
	})
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gather := webrtc.GatheringCompletePromise(pc)
	if err = pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gather:
	case <-time.After(5 * time.Second):
		t.Fatal("browser ICE gathering timed out")
	}
	p.offer = pc.LocalDescription().SDP
	return p
}

func (p *webTestPeer) accept(t *testing.T, sdp string) {
	t.Helper()
	if err := p.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: sdp}); err != nil {
		t.Fatal(err)
	}
}

func assertWebAudio(t *testing.T, p *webTestPeer, carrier *phone, sdp []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	for p.pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
		select {
		case <-ctx.Done():
			t.Fatalf("WebRTC connection state %s", p.pc.ConnectionState())
		case <-time.After(5 * time.Millisecond):
		}
	}
	packet := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 0, SequenceNumber: 1, Timestamp: 160, SSRC: 22}, Payload: make([]byte, 160)}
	if err := p.track.WriteRTP(&packet); err != nil {
		t.Fatal(err)
	}
	carrier.rtp.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 2048)
	n, _, err := carrier.rtp.ReadFromUDP(buf)
	var fromBrowser rtp.Packet
	if err != nil || fromBrowser.Unmarshal(buf[:n]) != nil || fromBrowser.PayloadType != 8 || len(fromBrowser.Payload) != 160 {
		t.Fatalf("browser-to-SIP G.711 audio: %v", err)
	}
	packet.PayloadType = 8
	wire, err := packet.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = carrier.rtp.WriteToUDP(wire, advertisedAudio(t, sdp)); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-p.packets:
		if got.PayloadType != 0 || len(got.Payload) != 160 {
			t.Fatal("SIP-to-browser G.711 audio could not be decoded")
		}
	case <-ctx.Done():
		t.Fatal("browser did not receive SIP audio")
	}
}

func TestUserPhoneRegistrationStatus(t *testing.T) {
	ctx := t.Context()
	store, err := storage.Open(ctx, config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "phones.db")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	s, tenant, domain := callbackTestServer(t, store)
	_, user := callbackTestPhone(t, s, store, tenant, domain, "111")
	_, other := callbackTestPhone(t, s, store, tenant, domain, "112")
	status := func(u *storage.User, want bool) {
		t.Helper()
		st, err := s.WebPhone(ctx, u, WebRequest{Action: "status"})
		if err != nil || st.SIPRegistered != want || st.WebRegistered || st.Available || st.Session != "" || st.Call != nil {
			t.Fatalf("unexpected SIP status %+v %v", st, err)
		}
	}
	status(user, true)
	a, err := store.GetSIPExtension(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	reg := s.registrations[a.CredentialID]
	reg.expires = time.Now().Add(-time.Second)
	s.registrations[a.CredentialID] = reg
	s.mu.Unlock()
	status(user, false)
	status(other, true)
	disabled := *other
	disabled.Enabled = false
	status(&disabled, false)
}
