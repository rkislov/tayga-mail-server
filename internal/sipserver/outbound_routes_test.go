package sipserver

import (
	"context"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/miekg/dns"
	"github.com/tayga/tms/internal/config"
)

type testSRV struct{ t *testing.T }

func (r testSRV) LookupSRV(_ context.Context, service, proto, domain string) (string, []*net.SRV, error) {
	if service != "sip" || proto != "udp" || domain != "carrier.test." {
		r.t.Fatal("wrong SRV query")
	}
	return "", []*net.SRV{
		{Target: "b.test.", Priority: 20, Port: 5090},
		{Target: "untrusted.test.", Priority: 1, Port: 5060},
		{Target: "a.test.", Priority: 10, Port: 5070},
		{Target: "a.test.", Priority: 15, Port: 5070},
		{Target: ".", Priority: 0, Port: 5060},
	}, nil
}
func (r testSRV) LookupNetIP(_ context.Context, network, host string) ([]netip.Addr, error) {
	if network != "ip4" {
		r.t.Fatal("unexpected network")
	}
	return []netip.Addr{netip.MustParseAddr(map[string]string{"a.test.": "192.0.2.2", "b.test.": "192.0.2.1", "untrusted.test.": "192.0.2.3"}[host])}, nil
}

func TestSIPOutboundSRV(t *testing.T) {
	base := config.SIPTrunkConfig{Name: "first", Tenant: "org", CallerID: "+74951234567", Peer: "192.0.2.1:5060", MediaPorts: [2]uint16{19250, 19299}, SRVDomain: "carrier.test", SRVAddresses: []string{"192.0.2.2"}}
	cfg := config.SIPConfig{Enabled: true, Listen: "127.0.0.1:5060", Trunks: []config.SIPTrunkConfig{base}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"_sip._udp.example.com", "a..test", "bad.1-", "127.0.0.1"} {
		cfg.Trunks[0].SRVDomain = bad
		if cfg.Validate() == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	cfg.Trunks[0] = base
	for _, bad := range [][]string{{"first"}, {"missing"}, {"other", "other"}} {
		cfg.Trunks[0].Backups = bad
		if cfg.Validate() == nil {
			t.Fatal("invalid backups")
		}
	}
	cfg.Trunks[0].Backups = []string{"other"}
	other := base
	other.Tenant = "elsewhere"
	other.Name = "other"
	cfg.Trunks = append(cfg.Trunks, other)
	if cfg.Validate() == nil {
		t.Fatal("cross-organization backup")
	}
	if sameCredentialTarget(base, config.SIPTrunkConfig{Name: base.Name, Peer: base.Peer}) {
		t.Fatal("unconfirmed credentials moved to SRV target")
	}
	s, tenant, _ := callbackTestServer(t, newVoiceTestStore(t))
	if _, err := s.PutRouting(t.Context(), tenant.ID, RoutingPlan{Trunks: []RoutingTrunk{{SIPTrunkConfig: base}}}); err != nil {
		t.Fatal(err)
	}
	primary := s.routing.active.Load().trunks[0]
	got := primary.outbound(t.Context(), testSRV{t})
	if len(got) != 2 || got[0].peer.String() != "192.0.2.2:5070" || got[1].peer.String() != "192.0.2.1:5090" || got[0].domain != "carrier.test" || primary.peer.String() != base.Peer {
		t.Fatalf("unexpected SRV selection (%d)", len(got))
	}
	if got[0].mediaNets[0].Addr() != got[0].peer.Addr() {
		t.Fatal("wrong default media ACL")
	}
}

func configureBackup(t *testing.T, s *Server, tenant string, primary, spare *phone, queue *VoiceQueue) {
	t.Helper()
	plan := RoutingPlan{Trunks: []RoutingTrunk{
		{SIPTrunkConfig: config.SIPTrunkConfig{Name: "a", Peer: primary.conn.LocalAddr().String(), CallerID: "+74951230001", Backups: []string{"b"}, MediaPorts: [2]uint16{19300, 19349}}},
		{SIPTrunkConfig: config.SIPTrunkConfig{Name: "b", Peer: spare.conn.LocalAddr().String(), CallerID: "+74951230002", MediaPorts: [2]uint16{19350, 19399}}},
	}, Dialplan: []config.SIPDialRule{{Trunk: "a", Prefix: "+7495", Extensions: []string{"101"}}}}
	if queue != nil {
		plan.Voice.Queues = []VoiceQueue{*queue}
	}
	if _, err := s.PutRouting(t.Context(), tenant, plan); err != nil {
		t.Fatal(err)
	}
}

func TestSIPOutboundFailover(t *testing.T) {
	for _, mode := range []string{"503", "silent", "busy", "ringing"} {
		t.Run(mode, func(t *testing.T) {
			store := newVoiceTestStore(t)
			s, tenant, domain := callbackTestServer(t, store)
			office, _ := callbackTestPhone(t, s, store, tenant, domain, "101")
			a, b := newPhone(t, s, "a", "", ""), newPhone(t, s, "b", "", "")
			configureBackup(t, s, tenant.ID, a, b, nil)
			number := "+74955556677"
			call := office.authorize(office.start(sip.INVITE, "sip:"+number+"@"+s.addr.String(), "", []byte(office.sound())), "SHA-256")
			first := a.request(sip.INVITE)
			if mode == "ringing" {
				a.send(reply(first, 180, "Ringing", "", ""))
				office.response(180)
			}
			if mode != "silent" {
				code := 503
				if mode == "busy" {
					code = 486
				}
				a.send(reply(first, code, "Unavailable", "", ""))
				a.request(sip.ACK)
			}
			if mode == "busy" || mode == "ringing" {
				code := 486
				if mode == "ringing" {
					code = 480
				}
				office.send(office.dialogRequest(sip.ACK, call, office.response(code), false))
				b.conn.SetReadDeadline(time.Now().Add(180 * time.Millisecond))
				if _, _, e := b.conn.ReadFromUDP(make([]byte, 4096)); e == nil {
					t.Fatal("placed a second call after progress/busy")
				}
				return
			}
			next := b.requestWithin(sip.INVITE, 6*time.Second)
			if next.From().Address.User != "+74951230002" || next.Recipient.User != number {
				t.Fatal("wrong backup identity")
			}
			b.send(reply(next, 200, "OK", "<sip:"+number+"@"+b.conn.LocalAddr().String()+">", b.sound()))
			b.request(sip.ACK)
			ok := office.response(200)
			office.send(office.dialogRequest(sip.ACK, call, ok, true))
			assertRelayedAudio(t, office, b, ok.Body(), next.Body())
			assertRelayedAudio(t, b, office, next.Body(), ok.Body())
			office.send(office.dialogRequest(sip.BYE, call, ok, true))
			office.response(200)
			b.send(reply(b.request(sip.BYE), 200, "OK", "", ""))
		})
	}
}

// Exercise a real SRV + A exchange and the selected UDP destination without
// changing the machine's resolver or contacting a carrier.
func TestSIPOutboundDNSWire(t *testing.T) {
	store := newVoiceTestStore(t)
	s, tenant, domain := callbackTestServer(t, store)
	office, _ := callbackTestPhone(t, s, store, tenant, domain, "101")
	a, b := newPhone(t, s, "a", "", ""), newPhone(t, s, "b", "", "")
	sock, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &dns.Server{PacketConn: sock, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, req *dns.Msg) {
		res := new(dns.Msg)
		res.SetReply(req)
		for _, q := range req.Question {
			header := dns.RR_Header{Name: q.Name, Rrtype: q.Qtype, Class: dns.ClassINET, Ttl: 60}
			switch {
			case q.Qtype == dns.TypeSRV && q.Name == "_sip._udp.carrier.test.":
				res.Answer = append(res.Answer, &dns.SRV{Hdr: header, Port: uint16(b.conn.LocalAddr().(*net.UDPAddr).Port), Target: "pop.carrier.test.", Weight: 10})
			case q.Qtype == dns.TypeA && q.Name == "pop.carrier.test.":
				res.Answer = append(res.Answer, &dns.A{Hdr: header, A: net.IPv4(127, 0, 0, 1)})
			}
		}
		_ = w.WriteMsg(res)
	})}
	stopped := make(chan error, 1)
	go func() { stopped <- server.ActivateAndServe() }()
	defer func() {
		server.Shutdown()
		sock.Close()
		if e := <-stopped; e != nil {
			t.Error(e)
		}
	}()
	s.sipDNS = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp4", sock.LocalAddr().String())
	}}
	spec := config.SIPTrunkConfig{Name: "srv", Peer: a.conn.LocalAddr().String(), CallerID: "+74951230001", SRVDomain: "carrier.test", MediaPorts: [2]uint16{19500, 19549}}
	if _, err = s.PutRouting(t.Context(), tenant.ID, RoutingPlan{Trunks: []RoutingTrunk{{SIPTrunkConfig: spec}}, Dialplan: []config.SIPDialRule{{Trunk: "srv", Prefix: "+7495", Extensions: []string{"101"}}}}); err != nil {
		t.Fatal(err)
	}
	number := "+74955556677"
	outgoing := office.authorize(office.start(sip.INVITE, "sip:"+number+"@"+s.addr.String(), "", []byte(office.sound())), "SHA-256")
	inv := b.request(sip.INVITE)
	if inv.Recipient.Host != "carrier.test" || inv.Recipient.User != number {
		t.Fatalf("wrong SRV authority %s", inv.Recipient.String())
	}
	b.send(reply(inv, 200, "OK", "<sip:"+number+"@"+b.conn.LocalAddr().String()+">", b.sound()))
	b.request(sip.ACK)
	ok := office.response(200)
	office.send(office.dialogRequest(sip.ACK, outgoing, ok, true))
	assertRelayedAudio(t, office, b, ok.Body(), inv.Body())
	assertRelayedAudio(t, b, office, inv.Body(), ok.Body())
	office.send(office.dialogRequest(sip.BYE, outgoing, ok, true))
	office.response(200)
	b.send(reply(b.request(sip.BYE), 200, "OK", "", ""))
}
