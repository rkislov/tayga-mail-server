package sipserver

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func newVoiceTestStore(t *testing.T) storage.Driver {
	t.Helper()
	st, err := storage.Open(t.Context(), config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "voice.db")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestHotSIPRouting(t *testing.T) {
	st := newVoiceTestStore(t)
	ctx := t.Context()
	a, err := st.CreateTenant(ctx, "office")
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.CreateTenant(ctx, "other")
	if err != nil {
		t.Fatal(err)
	}
	secret := make([]byte, 32)
	s, err := Start(ctx, config.SIPConfig{Listen: "127.0.0.1:0"}, "sip.test", st, slog.New(slog.NewTextHandler(io.Discard, nil)), secret)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	peer := newPhone(t, s, "+74955550123", "", "")
	did := "+74951230000"
	password := "test-password-do-not-return"
	trunk := RoutingTrunk{SIPTrunkConfig: config.SIPTrunkConfig{Name: "city", Peer: peer.conn.LocalAddr().String(), MediaPorts: [2]uint16{18000, 18009}, Inbound: map[string]string{did: "101"}, CallerID: did, Username: "carrier"}, Password: &password}
	updated, err := s.PutRouting(ctx, a.ID, RoutingPlan{Trunks: []RoutingTrunk{trunk}, Dialplan: []config.SIPDialRule{{Trunk: "city", Prefix: "+7495", Extensions: []string{"101"}}}})
	if err != nil || updated.Revision != 1 || !updated.Trunks[0].PasswordSet || updated.Trunks[0].Password != nil {
		t.Fatalf("unexpected first commit %v %+v", err, updated)
	}
	if route := s.routing.active.Load().dialTrunk(&storage.SIPExtension{TenantID: a.ID, Number: "101"}, did); route.trunk == nil || route.number != did || route.rule != 1 {
		t.Fatal("outbound change did not go live")
	}
	if route := s.routing.active.Load().dialTrunk(&storage.SIPExtension{TenantID: b.ID, Number: "101"}, did); route.trunk != nil {
		t.Fatal("outgoing rule leaked to another organization")
	}
	req := peer.start(sip.INVITE, "sip:"+did+"@"+s.addr.String(), "", []byte(peer.sound()))
	if _, _, ext, ok := s.routing.active.Load().incomingRoute(req); !ok || ext != "101" {
		t.Fatal("inbound rule did not go live")
	}
	if _, err = s.PutRouting(ctx, b.ID, RoutingPlan{Trunks: []RoutingTrunk{trunk}}); !errors.Is(err, ErrSIPRoutingInvalid) {
		t.Fatalf("duplicate peer DID: %v", err)
	}
	if _, err = s.PutRouting(ctx, a.ID, RoutingPlan{}); !errors.Is(err, storage.ErrSIPRoutingConflict) {
		t.Fatalf("stale revision: %v", err)
	}
	updated.Trunks[0].Inbound[did] = "102"
	updated.Dialplan = nil
	updated, err = s.PutRouting(ctx, a.ID, updated)
	if err != nil || updated.Revision != 2 {
		t.Fatalf("second commit: %v", err)
	}
	if _, _, ext, ok := s.routing.active.Load().incomingRoute(req); !ok || ext != "102" {
		t.Fatal("old inbound route remained active")
	}
	if route := s.routing.active.Load().dialTrunk(&storage.SIPExtension{TenantID: a.ID, Number: "101"}, did); route.trunk != nil {
		t.Fatal("deleted outbound rule is still active")
	}
	rows, err := st.ListSIPRouting(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if strings.Contains(row.Document, password) {
			t.Fatal("password persisted in clear text")
		}
	}
	s.Close()
	s2, err := Start(ctx, config.SIPConfig{Listen: "127.0.0.1:0"}, "sip.test", st, slog.New(slog.NewTextHandler(io.Discard, nil)), secret)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if s2.routing.active.Load().trunks[0].credentials.Password != password {
		t.Fatal("trunk password did not survive reloading")
	}
}

func TestSIPVoiceServices(t *testing.T) { testSIPVoiceServices(t, newVoiceTestStore(t)) }
func TestSIPVoiceServicesPostgres(t *testing.T) {
	st, _ := postgresfixture.Open(t)
	testSIPVoiceServices(t, st)
}

func testSIPVoiceServices(t *testing.T, st storage.Driver) {
	ctx := t.Context()
	tenant, err := st.CreateTenant(ctx, "office")
	if err != nil {
		t.Fatal(err)
	}
	d, err := st.CreateDomain(ctx, tenant.ID, "office.test")
	if err != nil {
		t.Fatal(err)
	}
	s, err := Start(ctx, config.SIPConfig{Listen: "127.0.0.1:0"}, "sip.test", st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	user := func(name, ext string, reg bool) (*storage.User, *phone) {
		t.Helper()
		u, err := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: d.ID, Email: name + "@office.test", LocalPart: name, Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		pass, err := Provision(ctx, st, u, ext)
		if err != nil {
			t.Fatal(err)
		}
		if !reg {
			return u, nil
		}
		p := newPhone(t, s, ext, u.Email, pass)
		p.authorize(p.start(sip.REGISTER, "sip:"+p.server.String(), "", nil), "SHA-256")
		p.response(200)
		return u, p
	}
	callerUser, caller := user("caller", "101", true)
	_, agent := user("agent", "102", true)
	mailbox, _ := user("mailbox", "103", false)
	_, err = s.PutRouting(ctx, tenant.ID, RoutingPlan{Voice: VoiceConfig{Voicemail: true, Recording: true,
		Menus:  []VoiceMenu{{Extension: "700", Prompt: wavePCM(tone(440, 250), 1), Options: map[string]string{"1": "710"}}},
		Queues: []VoiceQueue{{Extension: "710", Agents: []string{"102"}, WaitSeconds: 15}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	dial := func(ext string) (*sip.Request, *sip.Response) {
		t.Helper()
		req := caller.authorize(caller.start(sip.INVITE, "sip:"+ext+"@"+s.addr.String(), "", []byte(caller.sound())), "SHA-256")
		res := caller.response(200)
		caller.send(caller.dialogRequest(sip.ACK, req, res, true))
		return req, res
	}
	ivr, res := dial("700")
	info := caller.dialogRequest(sip.INFO, ivr, res, true)
	info.CSeq().SeqNo++
	info.AppendHeader(sip.NewHeader("Content-Type", "application/dtmf-relay"))
	info.SetBody([]byte("Signal=1\r\nDuration=160\r\n"))
	caller.send(info)
	caller.response(200)
	invite := agent.request(sip.INVITE)
	if invite.Recipient.User != "102" {
		t.Fatal("menu did not route to queue agent")
	}
	agent.send(reply(invite, 200, "OK", "<sip:102@"+agent.conn.LocalAddr().String()+">", agent.sound()))
	agent.request(sip.ACK)
	time.Sleep(80 * time.Millisecond)
	sendVoiceRTP(t, caller.rtp, advertisedAudio(t, res.Body()))
	sendVoiceRTP(t, agent.rtp, advertisedAudio(t, invite.Body()))
	readForwardedRTP(t, agent.rtp)
	readForwardedRTP(t, caller.rtp)
	caller.send(caller.dialogRequest(sip.BYE, ivr, res, true))
	caller.response(200)
	agent.send(reply(agent.request(sip.BYE), 200, "OK", "", ""))
	recording := waitMedia(t, st, tenant.ID, "", "recording")
	if recording.Recipient != "102" {
		t.Fatalf("recording linked to wrong agent: %+v", recording)
	}
	audio, err := st.ReadSIPMedia(ctx, tenant.ID, "", "recording", recording.ID)
	if err != nil || len(audio) <= 44 || audio[22] != 2 {
		t.Fatalf("stereo recording unavailable: %v", err)
	}

	waitSIPIdle(t, s, callerUser.ID)
	msg, mailRes := dial("103")
	greeting := s.routing.active.Load().voice[tenant.ID].announcement("", promptVoicemail)
	voicemailAddr := advertisedAudio(t, mailRes.Body())
	// A busy machine can deliver the greeting more slowly than real time.
	// The recording tap is armed before the first packet of the cue.
	caller.rtp.SetReadDeadline(time.Now().Add(time.Duration(len(greeting))*time.Second/16000 + 12*time.Second))
	var buffer [2048]byte
	for {
		n, source, err := caller.rtp.ReadFromUDP(buffer[:])
		if err != nil {
			t.Fatalf("voicemail recording cue: %v", err)
		}
		var pkt rtp.Packet
		if source.Port == voicemailAddr.Port && source.IP.Equal(voicemailAddr.IP) && pkt.Unmarshal(buffer[:n]) == nil && pkt.PayloadType == 0 && pkt.Timestamp >= uint32(len(greeting)/2) {
			break
		}
	}
	sendVoiceRTP(t, caller.rtp, voicemailAddr)
	time.Sleep(40 * time.Millisecond)
	caller.send(caller.dialogRequest(sip.BYE, msg, mailRes, true))
	caller.response(200)
	voicemail := waitMedia(t, st, tenant.ID, mailbox.ID, "voicemail")
	audio, err = st.ReadSIPMedia(ctx, tenant.ID, mailbox.ID, "voicemail", voicemail.ID)
	if err != nil || len(audio) <= 44 || audio[22] != 1 {
		t.Fatalf("voicemail unavailable: %v", err)
	}
	if _, err = st.ReadSIPMedia(ctx, tenant.ID, "", "voicemail", voicemail.ID); !errors.Is(err, storage.ErrNotFound) {
		t.Fatal("mailbox recording escaped user scope")
	}
	entries, err := st.ListSIPExtensions(ctx, tenant.ID)
	if err != nil || len(entries) != 3 || entries[0].Extension != "101" {
		t.Fatalf("directory: %+v %v", entries, err)
	}
	_, destination := user("destination", "104", true)
	waitSIPIdle(t, s, callerUser.ID)
	first := caller.authorize(caller.start(sip.INVITE, "sip:102@"+s.addr.String(), "", []byte(caller.sound())), "SHA-256")
	firstAgent := agent.request(sip.INVITE)
	agentAnswer := reply(firstAgent, 200, "OK", "<sip:102@"+agent.conn.LocalAddr().String()+">", agent.sound())
	agent.send(agentAnswer)
	agent.request(sip.ACK)
	firstAnswer := caller.response(200)
	caller.send(caller.dialogRequest(sip.ACK, first, firstAnswer, true))
	transfer := agent.hangUpIncoming(firstAgent, agentAnswer)
	transfer.Method = sip.REFER
	transfer.CSeq().MethodName = sip.REFER
	transfer.AppendHeader(sip.NewHeader("Refer-To", "<sip:104@"+s.addr.String()+">"))
	agent.send(transfer)
	refer := caller.request(sip.REFER)
	if refer.GetHeader("Refer-To") == nil || !strings.Contains(refer.GetHeader("Refer-To").Value(), "104@") {
		t.Fatal("wrong transfer destination")
	}
	caller.send(reply(refer, 202, "Accepted", "", ""))
	agent.response(202)
	second := caller.authorize(caller.start(sip.INVITE, "sip:104@"+s.addr.String(), "", []byte(caller.sound())), "SHA-256")
	secondLeg := destination.request(sip.INVITE)
	destination.send(reply(secondLeg, 200, "OK", "<sip:104@"+destination.conn.LocalAddr().String()+">", destination.sound()))
	destination.request(sip.ACK)
	secondAnswer := caller.response(200)
	caller.send(caller.dialogRequest(sip.ACK, second, secondAnswer, true))
	caller.send(caller.dialogRequest(sip.BYE, first, firstAnswer, true))
	caller.response(200)
	agent.send(reply(agent.request(sip.BYE), 200, "OK", "", ""))
	caller.send(caller.dialogRequest(sip.BYE, second, secondAnswer, true))
	caller.response(200)
	destination.send(reply(destination.request(sip.BYE), 200, "OK", "", ""))
}

func waitSIPIdle(t *testing.T, s *Server, userID string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		s.mu.Lock()
		busy := s.busy[userID] > 0
		s.mu.Unlock()
		if !busy {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("completed call did not release its SIP reservation")
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func sendVoiceRTP(t *testing.T, conn *net.UDPConn, to *net.UDPAddr) {
	t.Helper()
	p := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 0, SequenceNumber: 770, Timestamp: 160, SSRC: 0x1234}, Payload: make([]byte, 160)}
	wire, err := p.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.WriteToUDP(wire, to); err != nil {
		t.Fatal(err)
	}
}

func readForwardedRTP(t *testing.T, conn *net.UDPConn) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1024)
	for {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			t.Fatal(err)
		}
		var pkt rtp.Packet
		if pkt.Unmarshal(buf[:n]) == nil && pkt.SSRC == 0x1234 {
			return
		}
	}
}

func waitMedia(t *testing.T, st storage.Driver, tenant, user, kind string) storage.SIPMedia {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		rows, err := st.ListSIPMedia(ctx, tenant, user, kind)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) > 0 {
			return rows[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no %s saved", kind)
	return storage.SIPMedia{}
}
