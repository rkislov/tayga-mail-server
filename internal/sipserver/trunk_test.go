package sipserver

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"
	"github.com/pion/rtcp"
	"github.com/pion/sdp/v3"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestSIPTrunk(t *testing.T) {
	store, err := storage.Open(t.Context(), config.StorageConfig{Driver: "sqlite",
		SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "trunk.db")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	testSIPTrunk(t, store)
}

func TestSIPTrunkPostgres(t *testing.T) {
	store, _ := postgresfixture.Open(t)
	testSIPTrunk(t, store)
}

func testSIPTrunk(t *testing.T, store storage.Driver) {
	t.Helper()
	const did = "+74951230000"
	const destination = "+74954561234"
	const login = "tayga-carrier"
	const password = "test-password"
	t.Setenv("TAYGA_TEST_TRUNK_PASSWORD", password)
	ctx := t.Context()
	makeUser := func(organization, domain string) *storage.User {
		t.Helper()
		tenant, err := store.CreateTenant(ctx, organization)
		if err != nil {
			t.Fatal(err)
		}
		d, err := store.CreateDomain(ctx, tenant.ID, domain)
		if err != nil {
			t.Fatal(err)
		}
		user, err := store.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: d.ID,
			Email: "member@" + d.Name, LocalPart: "member", AuthSource: "local", Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		return user
	}
	local, foreign := makeUser("office", "office.test"), makeUser("foreign", "foreign.test")
	peer, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { peer.Close() })
	// Allocate from a kernel-picked block near an ephemeral port to avoid a fixed test port.
	base := uint16((min(peer.LocalAddr().(*net.UDPAddr).Port, 65500) - 12) / 2 * 2)
	cfg := config.SIPConfig{Listen: "127.0.0.1:0", Trunk: &config.SIPTrunkConfig{
		Tenant: "office", Peer: peer.LocalAddr().String(), Domain: "carrier.test", MediaPorts: [2]uint16{base, base + 31},
		Register: true, Username: login, PasswordEnv: "TAYGA_TEST_TRUNK_PASSWORD", CallerID: did,
		Inbound: map[string]string{did: "101"}, OutboundExtensions: []string{"101"}, OutboundPrefixes: []string{"+7495"},
	}}
	s, err := Start(ctx, cfg, "sip.test", store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	carrier := newPhone(t, s, destination, "", "")
	carrier.conn = peer
	challenge := digest.Challenge{Realm: "carrier.test", Algorithm: "MD5", Nonce: "carrier-nonce", QOP: []string{"auth"}}
	reg := carrier.request(sip.REGISTER)
	if reg.To().Address.User != login || reg.Contact().Address.User != login || reg.Contact().Address.Port != int(s.addr.Port()) {
		t.Fatal("invalid trunk registration identity or Contact")
	}
	answer := reply(reg, 401, "Unauthorized", "", "")
	answer.AppendHeader(sip.NewHeader("WWW-Authenticate", challenge.String()))
	carrier.send(answer)
	reg = carrier.request(sip.REGISTER)
	assertCarrierDigest(t, reg, "Authorization", challenge, login, password)
	carrier.send(reply(reg, 200, "OK", "<sip:"+login+"@"+s.addr.String()+">;expires=60", ""))

	register := func(u *storage.User) *phone {
		t.Helper()
		pass, err := Provision(ctx, store, u, "101")
		if err != nil {
			t.Fatal(err)
		}
		p := newPhone(t, s, "101", u.Email, pass)
		p.authorize(p.start(sip.REGISTER, "sip:"+s.addr.String(), "", nil), "SHA-256")
		p.response(200)
		return p
	}
	office, outsider := register(local), register(foreign)
	type checkResult struct {
		trunk TrunkDiagnostic
		err   error
	}
	probe := make(chan checkResult, 1)
	go func() {
		trunk, err := s.ProbeTrunk(ctx, local.TenantID, "legacy")
		probe <- checkResult{trunk, err}
	}()
	options := carrier.request(sip.OPTIONS)
	carrier.send(reply(options, 405, "Method Not Allowed", "", ""))
	checked := <-probe
	if checked.err != nil || checked.trunk.Probe == nil || checked.trunk.Probe.Status != 405 ||
		checked.trunk.Registration == nil || checked.trunk.Registration.Status != 200 || checked.trunk.RegisteredUntil == nil {
		t.Fatalf("unexpected trunk diagnostic: %+v", checked)
	}
	if _, err := s.ProbeTrunk(ctx, local.TenantID, "legacy"); !errors.Is(err, ErrTrunkProbeBusy) {
		t.Fatalf("recent OPTIONS check was repeated: %v", err)
	}
	if _, err := s.ProbeTrunk(ctx, foreign.TenantID, "legacy"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("trunk exposed to another organization: %v", err)
	}
	dial := func(p *phone, number, sdpBody string) *sip.Request {
		return p.authorize(p.start(sip.INVITE, "sip:"+number+"@"+s.addr.String(), "", []byte(sdpBody)), "SHA-256")
	}
	for _, data := range []struct {
		caller *phone
		number string
	}{{office, "+12125550123"}, {outsider, destination}} {
		req := dial(data.caller, data.number, data.caller.sound())
		data.caller.send(data.caller.dialogRequest(sip.ACK, req, data.caller.response(403), false))
	}
	unknown := carrier.start(sip.INVITE, "sip:+74959999999@"+s.addr.String(), "", []byte(carrier.sound()))
	carrier.send(unknown)
	carrier.send(carrier.dialogRequest(sip.ACK, unknown, carrier.response(404), false))
	spoof := outsider.start(sip.INVITE, "sip:"+did+"@"+s.addr.String(), "", []byte(outsider.sound()))
	outsider.send(spoof)
	outsider.send(outsider.dialogRequest(sip.ACK, spoof, outsider.response(401), false))

	// Simulate a phone advertising a private RTP address and an untranslated
	// UDP port. The relay learns the observed port from its first media packet.
	privateOffer := strings.ReplaceAll(office.sound(), "127.0.0.1", "192.0.2.1")
	privateOffer = strings.Replace(privateOffer, "m=audio "+strconv.Itoa(office.rtp.LocalAddr().(*net.UDPAddr).Port), "m=audio 31412", 1)
	outgoing := dial(office, destination, privateOffer)
	onTrunk := carrier.request(sip.INVITE)
	if onTrunk.Recipient.User != destination || onTrunk.From().Address.User != did || onTrunk.GetHeader("Authorization") != nil {
		t.Fatal("invalid outbound trunk INVITE identity or credentials")
	}
	answer = reply(onTrunk, 407, "Proxy Authentication Required", "", "")
	answer.AppendHeader(sip.NewHeader("Proxy-Authenticate", challenge.String()))
	carrier.send(answer)
	carrier.request(sip.ACK)
	onTrunk = carrier.request(sip.INVITE)
	assertCarrierDigest(t, onTrunk, "Proxy-Authorization", challenge, login, password)
	carrierContact := "<sip:" + destination + "@" + peer.LocalAddr().String() + ">"
	carrier.send(reply(onTrunk, 183, "Session Progress", carrierContact, carrier.sound()))
	progress := office.response(183)
	assertRelayedAudio(t, office, carrier, progress.Body(), onTrunk.Body())
	assertRelayedAudio(t, carrier, office, onTrunk.Body(), progress.Body())
	carrier.send(reply(onTrunk, 200, "OK", carrierContact, carrier.sound()))
	carrier.request(sip.ACK)
	connected := office.response(200)
	office.send(office.dialogRequest(sip.ACK, outgoing, connected, true))
	assertRelayedAudio(t, office, carrier, connected.Body(), onTrunk.Body())
	receiverReport, err := (&rtcp.ReceiverReport{SSRC: 9, Reports: []rtcp.ReceptionReport{{SSRC: 0x01020304, FractionLost: 32, Jitter: 80}}}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	rtcpAddress := advertisedAudio(t, connected.Body())
	rtcpAddress.Port++
	if _, err := office.rtp.WriteToUDP(receiverReport, rtcpAddress); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(time.Second); ; {
		live, err := s.Diagnostics(ctx, local.TenantID, outgoing.CallID().Value())
		if err != nil {
			t.Fatal(err)
		}
		if len(live.Calls) == 1 && len(live.Calls[0].Media) == 2 && live.Calls[0].Media[0].RTCP != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("RTCP report was not received during the active call")
		}
		time.Sleep(time.Millisecond)
	}
	office.send(office.dialogRequest(sip.BYE, outgoing, connected, true))
	office.response(200)
	carrier.send(reply(carrier.request(sip.BYE), 200, "OK", "", ""))
	waitForTrunkHistory(t, store, local, 1)
	diag, err := s.Diagnostics(ctx, local.TenantID, outgoing.CallID().Value())
	if err != nil {
		t.Fatal(err)
	}
	if len(diag.Phones) != 1 || diag.Phones[0].Registration == nil || diag.Phones[0].Registration.Updated.IsZero() || len(diag.Calls) != 1 {
		t.Fatalf("missing registration or trace: %+v", diag)
	}
	trace := diag.Calls[0]
	if trace.Direction != "outbound" || trace.Route != "trunk_prefix" || trace.Prefix != "+7495" ||
		trace.Trunk != "legacy" || trace.Target != destination || len(trace.Media) != 2 || trace.Media[0].Packets == 0 || trace.Media[1].Packets == 0 {
		t.Fatalf("bad route or media observations: %+v", trace)
	}
	if trace.Media[0].RTCP == nil || trace.Media[0].RTCP.LossPercent != 12.5 || trace.Media[0].RTCP.Jitter != 80 {
		t.Fatalf("bad RTCP observation: %+v", trace.Media[0])
	}
	sawProgress, sawAnswer := false, false
	for _, response := range trace.Responses {
		sawProgress = sawProgress || response.Side == "destination" && response.Code == 183
		sawAnswer = sawAnswer || response.Side == "caller" && response.Code == 200
	}
	if !sawProgress || !sawAnswer {
		t.Fatalf("missing SIP responses: %+v", trace.Responses)
	}
	if diag, err := s.Diagnostics(ctx, local.TenantID, onTrunk.CallID().Value()); err != nil ||
		len(diag.Calls) != 1 || diag.Calls[0].CallID != outgoing.CallID().Value() {
		t.Fatalf("destination Call-ID did not resolve to the original call: %+v, %v", diag.Calls, err)
	}
	if diag, err := s.Diagnostics(ctx, local.TenantID, unknown.CallID().Value()); err != nil ||
		len(diag.Calls) != 1 || diag.Calls[0].Route != "unknown_did" || diag.Calls[0].Trunk != "legacy" {
		t.Fatalf("unmatched DID was not diagnosed: %+v, %v", diag.Calls, err)
	}
	if foreignDiag, err := s.Diagnostics(ctx, foreign.TenantID, outgoing.CallID().Value()); err != nil || len(foreignDiag.Calls) != 0 || len(foreignDiag.Trunks) != 0 {
		t.Fatalf("diagnostic data crossed organizations: %+v, %v", foreignDiag, err)
	}

	// The operator targets the REGISTER Contact and puts the actual DID in To.
	called := carrier.start(sip.INVITE, "sip:"+login+"@"+s.addr.String(), carrierContact, []byte(carrier.sound()))
	called.RemoveHeader("To")
	called.AppendHeader(sip.NewHeader("To", "<sip:"+strings.TrimPrefix(did, "+")+"@"+s.addr.String()+">"))
	carrier.send(called)
	onOffice := office.request(sip.INVITE)
	if onOffice.Recipient.User != "101" || onOffice.From().Address.User != destination {
		t.Fatal("inbound DID or caller ID was not delivered to the configured office")
	}
	office.send(reply(onOffice, 200, "OK", "<sip:101@"+office.conn.LocalAddr().String()+">", office.sound()))
	office.request(sip.ACK)
	connected = carrier.response(200)
	carrier.send(carrier.dialogRequest(sip.ACK, called, connected, true))
	assertRelayedAudio(t, carrier, office, connected.Body(), onOffice.Body())
	assertRelayedAudio(t, office, carrier, onOffice.Body(), connected.Body())
	carrier.send(carrier.dialogRequest(sip.BYE, called, connected, true))
	carrier.response(200)
	office.send(reply(office.request(sip.BYE), 200, "OK", "", ""))
	calls := waitForTrunkHistory(t, store, local, 2)
	directions := map[string]bool{}
	for _, call := range calls {
		if call.Status != 200 || call.Direction == "inbound" && (call.DID != did || call.CalleeID != local.ID) ||
			call.Direction == "outbound" && (call.CalleeExtension != destination || call.CallerID != local.ID) {
			t.Fatalf("bad trunk call record: %+v", call)
		}
		directions[call.Direction] = true
	}
	if !directions["inbound"] || !directions["outbound"] {
		t.Fatal("missing direction in call history")
	}
	if records, err := store.ListSIPCalls(ctx, foreign.TenantID, foreign.ID); err != nil || len(records) != 0 {
		t.Fatalf("foreign call history contains trunk traffic")
	}
	_ = outsider.conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	if _, _, err := outsider.conn.ReadFromUDP(make([]byte, 8192)); err == nil {
		t.Fatal("foreign organization received a trunk call on the same extension")
	}
}

func assertCarrierDigest(t *testing.T, req *sip.Request, header string, challenge digest.Challenge, user, password string) {
	t.Helper()
	if req.GetHeader(header) == nil {
		t.Fatalf("missing %s", header)
	}
	got, err := digest.ParseCredentials(req.GetHeader(header).Value())
	if err != nil {
		t.Fatal(err)
	}
	expected, err := digest.Digest(&challenge, digest.Options{Method: req.Method.String(), URI: req.Recipient.String(),
		Username: user, Password: password, Count: got.Nc, Cnonce: got.Cnonce})
	if err != nil || got.Username != user || got.Response != expected.Response {
		t.Fatal("incorrect carrier Digest response")
	}
}

func advertisedAudio(t *testing.T, body []byte) *net.UDPAddr {
	t.Helper()
	var session sdp.SessionDescription
	if err := session.Unmarshal(body); err != nil {
		t.Fatal(err)
	}
	audio, err := trunkAudio(&session)
	if err != nil {
		t.Fatal(err)
	}
	address := session.ConnectionInformation.Address.Address
	addr, err := net.ResolveUDPAddr("udp4", net.JoinHostPort(address, strconv.Itoa(audio.MediaName.Port.Value)))
	if err != nil {
		t.Fatal(err)
	}
	return addr
}

func assertRelayedAudio(t *testing.T, from, to *phone, seenBySender, seenByReceiver []byte) {
	t.Helper()
	sendTo, receiveFrom := advertisedAudio(t, seenBySender), advertisedAudio(t, seenByReceiver)
	if sendTo.String() == to.rtp.LocalAddr().String() || receiveFrom.String() == from.rtp.LocalAddr().String() {
		t.Fatal("SDP exposed a direct endpoint instead of the relay")
	}
	packet := []byte{0x80, 0, 0, 1, 0, 0, 0, 1, 1, 2, 3, 4, 255}
	if _, err := from.rtp.WriteToUDP(packet, sendTo); err != nil {
		t.Fatal(err)
	}
	_ = to.rtp.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 128)
	n, address, err := to.rtp.ReadFromUDP(buf)
	if err != nil || address.String() != receiveFrom.String() || !bytes.Equal(buf[:n], packet) {
		t.Fatalf("RTP relay failed: received %d bytes from %v, want %s: %v", n, address, receiveFrom, err)
	}
}

func waitForTrunkHistory(t *testing.T, store storage.Driver, user *storage.User, count int) []storage.SIPCall {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		calls, err := store.ListSIPCalls(t.Context(), user.TenantID, user.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(calls) == count {
			return calls
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("expected %d trunk call records", count)
	return nil
}
