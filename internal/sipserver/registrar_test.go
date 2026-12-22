package sipserver

import (
	"bufio"
	"context"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"
	"github.com/tayga/tms/internal/config"
)

func officeConfig(transport string, peers ...string) config.SIPConfig {
	c := config.SIPConfig{Listen: "127.0.0.1:0", Registrars: []config.SIPRegistrar{{
		Tenant: "office", Domain: "tms.test", Transport: transport, Peers: peers, SourceNetworks: []string{"127.0.0.0/8"},
		Lines: []config.SIPRegistrarLine{{Extension: "101", Username: "8101", PasswordEnv: "TEST_PBX_LINE", Prefixes: []string{"8", "+7"}}},
	}}}
	if transport == "tcp" {
		c.TCPListen = c.Listen
	}
	return c
}

func TestOfficeRegistrar(t *testing.T) {
	st, tenant, users := officePair(t)
	t.Setenv("TEST_PBX_LINE", "test-only")
	primary, pbx, extra := newPhone(t, &Server{}, "8900", "", ""), newPhone(t, &Server{}, "8901", "", ""), newPhone(t, &Server{}, "8902", "", "")
	cfg := officeConfig("udp", primary.conn.LocalAddr().String(), pbx.conn.LocalAddr().String())
	cfg.Registrars[0].ReturnPeers = []string{extra.conn.LocalAddr().String()}
	s, err := Start(t.Context(), cfg, "sip.test", st, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, p := range []*phone{primary, pbx, extra} {
		p.server = net.UDPAddrFromAddrPort(s.addr)
	}
	p := newPhone(t, s, "101", users["101"][0], users["101"][1])
	host := s.addr.String()
	p.authorize(p.start(sip.REGISTER, "sip:"+host, "", nil), "SHA-256")
	one := primary.request(sip.REGISTER)
	if one.To().Address.User != "8101" || one.Recipient.Host != "tms.test" || one.Contact().Address.User != "8101" || one.GetHeader("Authorization") != nil {
		t.Fatal("incorrect upstream identity")
	}
	primary.send(reply(one, 503, "Busy", "", ""))
	two := pbx.request(sip.REGISTER)
	chal := digest.Challenge{Realm: "tms.test", Nonce: "test-nonce", Algorithm: "SHA-256", QOP: []string{"auth"}}
	res := reply(two, 401, "Unauthorized", "", "")
	res.AppendHeader(sip.NewHeader("WWW-Authenticate", chal.String()))
	pbx.send(res)
	auth := pbx.request(sip.REGISTER)
	if auth.GetHeader("Authorization") == nil {
		t.Fatal("no upstream Digest")
	}
	creds, err := digest.ParseCredentials(auth.GetHeader("Authorization").Value())
	if err != nil || creds.Username != "8101" {
		t.Fatal("incorrect Digest user")
	}
	expected, err := digest.Digest(&chal, digest.Options{Method: "REGISTER", URI: auth.Recipient.String(), Username: "8101", Password: "test-only", Cnonce: creds.Cnonce, Count: creds.Nc})
	if err != nil || expected.Response != creds.Response {
		t.Fatal("wrong upstream Digest")
	}
	pbx.send(reply(auth, 200, "OK", "", ""))
	p.response(200)
	line := s.office[officeKey{tenant, "101"}]
	if line.active() == nil || line.active().route.peer.String() != pbx.conn.LocalAddr().String() {
		t.Fatal("wrong active registrar")
	}
	diag, err := s.Diagnostics(t.Context(), tenant, "")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, phone := range diag.Phones {
		if phone.Extension == "101" {
			found = phone.Registrar != nil && phone.Registrar.Peer == pbx.conn.LocalAddr().String() && phone.Registrar.Until != nil
		} else if phone.Registrar != nil {
			t.Fatal("unmapped line has PBX diagnostics")
		}
	}
	if !found {
		t.Fatal("active registrar not visible in diagnostics")
	}
	notify := extra.start(sip.NOTIFY, "sip:8101@"+host, "", nil)
	notify.AppendHeader(sip.NewHeader("Event", "message-summary"))
	notify.AppendHeader(sip.NewHeader("Content-Type", "application/simple-message-summary"))
	notify.SetBody([]byte("Messages-Waiting: yes\r\n"))
	extra.send(notify)
	forwarded := p.request(sip.NOTIFY)
	if forwarded.Recipient.User != "101" || string(forwarded.Body()) != string(notify.Body()) {
		t.Fatal("incorrect NOTIFY translation")
	}
	p.send(reply(forwarded, 200, "OK", "", ""))
	extra.response(200)

	for _, dest := range []string{"8102", "+74950000000", "84950000000"} {
		dial := p.authorize(p.start(sip.INVITE, "sip:"+dest+"@"+host, "", []byte(p.sound())), "SHA-256")
		inv := pbx.request(sip.INVITE)
		if inv.Recipient.User != dest || inv.From().Address.User != "8101" {
			t.Fatal("incorrect caller mapping")
		}
		pbx.send(reply(inv, 486, "Busy Here", "", ""))
		pbx.request(sip.ACK)
		p.send(p.dialogRequest(sip.ACK, dial, p.response(486), false))
	}
	incoming := extra.start(sip.INVITE, "sip:8101@"+host, "", []byte(extra.sound()))
	extra.send(incoming)
	inv := p.request(sip.INVITE)
	if inv.Recipient.User != "101" || inv.From().Address.User != "8902" {
		t.Fatal("wrong local extension")
	}
	p.send(reply(inv, 486, "Busy Here", "", ""))
	p.request(sip.ACK)
	extra.send(extra.dialogRequest(sip.ACK, incoming, extra.response(486), false))
	// Force a scheduled refresh, including recovery of the primary.
	b := *line.active()
	b.refresh = time.Now()
	line.current.Store(&b)
	refresh := primary.request(sip.REGISTER)
	if refresh.CallID().Value() != auth.CallID().Value() || refresh.CSeq().SeqNo <= auth.CSeq().SeqNo {
		t.Fatal("registration sequence regressed")
	}
	short := reply(refresh, 423, "Interval Too Brief", "", "")
	short.AppendHeader(sip.NewHeader("Min-Expires", "600"))
	primary.send(short)
	longer := primary.request(sip.REGISTER)
	if longer.GetHeader("Expires").Value() != "600" {
		t.Fatal("Min-Expires ignored")
	}
	primary.send(reply(longer, 200, "OK", "", ""))
	until := time.Now().Add(2 * time.Second)
	for line.active().route.peer.String() != primary.conn.LocalAddr().String() {
		if time.Now().After(until) {
			t.Fatal("no recovery")
		}
		time.Sleep(time.Millisecond)
	}
	release := p.start(sip.REGISTER, "sip:"+host, "", nil)
	release.AppendHeader(sip.NewHeader("Expires", "0"))
	p.authorize(release, "SHA-256")
	final := primary.request(sip.REGISTER)
	if final.GetHeader("Expires").Value() != "0" {
		t.Fatal("missing upstream release")
	}
	primary.send(reply(final, 200, "OK", "", ""))
	p.response(200)
	if line.active() != nil {
		t.Fatal("registration survived logout")
	}
}

func TestOfficeTCPRegistrar(t *testing.T) {
	st, _, users := officePair(t)
	t.Setenv("TEST_PBX_LINE", "test-only")
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	cfg := officeConfig("tcp", listener.Addr().String())
	s, err := Start(t.Context(), cfg, "sip.test", st, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p := newPhone(t, s, "101", users["101"][0], users["101"][1])
	p.authorize(p.start(sip.REGISTER, "sip:"+s.addr.String(), "", nil), "SHA-256")
	listener.SetDeadline(time.Now().Add(4 * time.Second))
	c, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	pbx := &phone{t: t, signaling: c, stream: bufio.NewReader(c), wire: "TCP"}
	reg := pbx.request(sip.REGISTER)
	if reg.Via().Transport != "TCP" || reg.Contact().Address.Port != s.tcpPort {
		t.Fatal("wrong TCP Contact")
	}
	pbx.send(reply(reg, 200, "OK", "", ""))
	p.response(200)
	dial := p.authorize(p.start(sip.INVITE, "sip:8300@"+s.addr.String(), "", []byte(p.sound())), "SHA-256")
	inv := pbx.request(sip.INVITE)
	if inv.Via().Transport != "TCP" {
		t.Fatal("TCP route lost")
	}
	pbx.send(reply(inv, 486, "Busy Here", "", ""))
	pbx.request(sip.ACK)
	p.send(p.dialogRequest(sip.ACK, dial, p.response(486), false))
}

type officeDNS struct{ t *testing.T }

func (r officeDNS) LookupSRV(_ context.Context, service, proto, domain string) (string, []*net.SRV, error) {
	if service != "sip" || proto != "tcp" || domain != "tms.test." {
		r.t.Fatal("incorrect SRV query")
	}
	return "", []*net.SRV{{Target: "pbx.test.", Port: 5060, Priority: 20}, {Target: "pbx.test.", Port: 5062, Priority: 10}, {Target: "pbx.test.", Port: 9999}}, nil
}
func (r officeDNS) LookupNetIP(_ context.Context, network, host string) ([]netip.Addr, error) {
	if network != "ip4" || host != "pbx.test." {
		r.t.Fatal("incorrect lookup")
	}
	return []netip.Addr{netip.MustParseAddr("192.0.2.3"), netip.MustParseAddr("192.0.2.1")}, nil
}

func TestOfficeSRV(t *testing.T) {
	cfg := officeConfig("tcp", "192.0.2.1:5060", "192.0.2.1:5062")
	r := &cfg.Registrars[0]
	r.SRVDomain = r.Domain
	line := officeLine{profile: r}
	peers := line.candidates(t.Context(), &Server{sipDNS: officeDNS{t}})
	if !slices.Equal(peers, []netip.AddrPort{netip.MustParseAddrPort("192.0.2.1:5062"), netip.MustParseAddrPort("192.0.2.1:5060")}) {
		t.Fatalf("SRV trust/order %v", peers)
	}
	if err := cfg.ValidateRegistrars(); err != nil {
		t.Fatal(err)
	}
	r.Lines = append(r.Lines, r.Lines[0])
	r.Lines[1].Extension = "102"
	if cfg.ValidateRegistrars() == nil {
		t.Fatal("ambiguous return route accepted")
	}
}

// Exercise WebPhone as a real client of the PBX adapter. This is a local SIP
// fixture, not a claim of interoperability with any particular PBX firmware.
func TestOfficePBXWebCalls(t *testing.T) {
	st, _, lines := officePair(t)
	ctx := t.Context()
	t.Setenv("TEST_PBX_LINE", "test-only")
	pbx := newPhone(t, &Server{}, "8902", "", "")
	cfg := officeConfig("udp", pbx.conn.LocalAddr().String())
	cfg.WebRTC = &config.SIPWebRTCConfig{Listen: "127.0.0.1:0"}
	s, err := Start(ctx, cfg, "sip.test", st, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	pbx.server = net.UDPAddrFromAddrPort(s.addr)
	user, err := st.GetUserByEmail(ctx, lines["101"][0])
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		state WebState
		err   error
	}
	started := make(chan result, 1)
	go func() {
		state, err := s.WebPhone(ctx, user, WebRequest{Action: "start"})
		started <- result{state, err}
	}()
	reg := pbx.request(sip.REGISTER)
	pbx.send(reply(reg, 200, "OK", "", ""))
	first := <-started
	if first.err != nil || first.state.Session == "" {
		t.Fatalf("web registration %v", first.err)
	}
	web := func(req WebRequest) WebState {
		t.Helper()
		req.Session = first.state.Session
		state, err := s.WebPhone(ctx, user, req)
		if err != nil {
			t.Fatalf("web %s %v", req.Action, err)
		}
		return state
	}
	wait := func(want string) WebCallState {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			v := web(WebRequest{Action: "status"})
			if v.Call != nil && v.Call.State == want {
				return *v.Call
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("no state %s", want)
		return WebCallState{}
	}
	contact := "<sip:8902@" + pbx.conn.LocalAddr().String() + ">"
	offer := strings.Replace(pbx.sound(), "RTP/AVP 0", "RTP/AVP 8", 1)
	browser := newWebTestPeer(t)
	outgoing := web(WebRequest{Action: "dial", Number: "+74950000000", Offer: browser.offer})
	browser.accept(t, outgoing.Answer)
	inv := pbx.request(sip.INVITE)
	if inv.Recipient.User != "+74950000000" || inv.From().Address.User != "8101" || inv.GetHeader(webSIPHeader) != nil {
		t.Fatal("incorrect outbound SIP identity")
	}
	pbx.send(reply(inv, 200, "OK", contact, offer))
	pbx.request(sip.ACK)
	active := wait("active")
	assertWebAudio(t, browser, pbx, inv.Body())
	web(WebRequest{Action: "hangup", CallID: active.ID})
	pbx.send(reply(pbx.request(sip.BYE), 200, "OK", "", ""))
	wait("ended")
	inbound := pbx.start(sip.INVITE, "sip:8101@"+s.addr.String(), contact, []byte(offer))
	pbx.send(inbound)
	pbx.response(180)
	ringing := wait("ringing")
	if ringing.Number != "8902" {
		t.Fatal("PBX extension was rewritten")
	}
	second := newWebTestPeer(t)
	answer := web(WebRequest{Action: "answer", CallID: ringing.ID, Offer: second.offer})
	second.accept(t, answer.Answer)
	connected := pbx.response(200)
	pbx.send(pbx.dialogRequest(sip.ACK, inbound, connected, true))
	wait("active")
	assertWebAudio(t, second, pbx, connected.Body())
	pbx.send(pbx.dialogRequest(sip.BYE, inbound, connected, true))
	pbx.response(200)
	wait("ended")
	web(WebRequest{Action: "stop"})
	final := pbx.request(sip.REGISTER)
	if final.GetHeader("Expires").Value() != "0" {
		t.Fatal("web session leaked a registration")
	}
	pbx.send(reply(final, 200, "OK", "", ""))
	// Wait for the release transaction before tearing down the local server.
	for _, line := range s.office {
		line.mu.Lock()
		bound := line.current.Load() != nil
		line.mu.Unlock()
		if bound {
			t.Fatal("web registration still active")
		}
	}
}

func TestOfficeRegistrationPolicy(t *testing.T) {
	st, _, lines := officePair(t)
	t.Setenv("TEST_PBX_LINE", "test-only")
	pbx := newPhone(t, &Server{}, "8902", "", "")
	for _, blocked := range []bool{false, true} {
		cfg := officeConfig("udp", pbx.conn.LocalAddr().String())
		if blocked {
			cfg.Registrars[0].SourceNetworks = []string{"192.0.2.0/24"}
		}
		s, err := Start(t.Context(), cfg, "sip.test", st, slog.Default())
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		pbx.server = net.UDPAddrFromAddrPort(s.addr)
		p := newPhone(t, s, "101", lines["101"][0], lines["101"][1])
		p.authorize(p.start(sip.REGISTER, "sip:"+s.addr.String(), "", nil), "SHA-256")
		if blocked {
			p.response(403)
		} else {
			reg := pbx.request(sip.REGISTER)
			pbx.send(reply(reg, 403, "Forbidden", "", ""))
			p.response(503)
		}
		s.mu.Lock()
		n := len(s.registrations)
		s.mu.Unlock()
		if n != 0 {
			t.Fatal("failed REGISTER installed a local contact")
		}
	}
}
