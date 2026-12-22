package sipserver

import (
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestSIPQueueCallbackKeepsPosition(t *testing.T) {
	testSIPQueueCallbackKeepsPosition(t, newVoiceTestStore(t))
}

func TestSIPQueueCallbackKeepsPositionPostgres(t *testing.T) {
	store, _ := postgresfixture.Open(t)
	testSIPQueueCallbackKeepsPosition(t, store)
}

func testSIPQueueCallbackKeepsPosition(t *testing.T, store storage.Driver) {
	s, tenant, domain := callbackTestServer(t, store)
	ctx := t.Context()
	caller, _ := callbackTestPhone(t, s, store, tenant, domain, "101")
	agent, agentUser := callbackTestPhone(t, s, store, tenant, domain, "102")
	newer, _ := callbackTestPhone(t, s, store, tenant, domain, "103")
	queue := VoiceQueue{Extension: "710", Agents: []string{"102"}, WaitSeconds: 30, WrapSeconds: 30,
		Callback: &QueueCallbackConfig{Digit: "1", Prompt: wavePCM(tone(425, 120), 1)}}
	if _, err := s.PutRouting(ctx, tenant.ID, RoutingPlan{Voice: VoiceConfig{Queues: []VoiceQueue{queue}}}); err != nil {
		t.Fatal(err)
	}
	change := func(action QueueAction) {
		t.Helper()
		if _, err := s.ChangeQueueParticipation(ctx, agentUser, queue.Extension, action); err != nil {
			t.Fatal(err)
		}
	}
	change(QueuePause)
	dial := func(p *phone) (*sip.Request, *sip.Response) {
		in := p.authorize(p.start(sip.INVITE, "sip:710@"+s.addr.String(), "", []byte(p.sound())), "SHA-256")
		ready := p.response(200)
		p.send(p.dialogRequest(sip.ACK, in, ready, true))
		return in, ready
	}
	first, firstAnswer := dial(caller)
	other, otherAnswer := dial(newer)
	callbackDTMF(t, caller, first, firstAnswer, "1")
	// The handset reuses its RTP socket for the callback. Consume the original
	// call's announcement as it plays so it can't fill the UDP receive queue.
	confirmation := s.routing.active.Load().voice[tenant.ID].announcement("", promptCallbackSuccess)
	expectServiceAudio(t, caller, confirmation, true)
	caller.send(reply(caller.requestWithin(sip.BYE, 10*time.Second), 200, "OK", "", ""))
	job := waitCallbackState(t, store, tenant.ID, storage.SIPCallbackWaiting)
	overview, err := s.QueueOverview(ctx, tenant.ID)
	if err != nil || len(overview) != 1 || overview[0].Waiting != 1 || overview[0].CallbackWaiting != 1 || !overview[0].Agents[0].Paused {
		t.Fatalf("bad pending callback overview: %+v, %v", overview, err)
	}
	_ = agent.conn.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
	if _, _, err := agent.conn.ReadFromUDP(make([]byte, 8192)); err == nil {
		t.Fatal("queue offered a callback to a paused agent")
	}
	change(QueueResume)
	offer := agent.request(sip.INVITE)
	if offer.From().Address.User != "101" {
		t.Fatalf("newer caller advanced before callback: %s", offer.From().Address.User)
	}
	_ = caller.conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, _, err := caller.conn.ReadFromUDP(make([]byte, 8192)); err == nil {
		t.Fatal("customer was called before the agent accepted")
	}
	operatorAnswer := reply(offer, 200, "OK", "<sip:102@"+agent.conn.LocalAddr().String()+">", agent.sound())
	agent.send(operatorAnswer)
	agent.request(sip.ACK)
	in := caller.request(sip.INVITE)
	if in.Recipient.User != "101" || in.From().Address.User != "710" {
		t.Fatalf("invalid callback destination or queue identity: %s", in.Recipient.String())
	}
	waitCallbackState(t, store, tenant.ID, storage.SIPCallbackDialing)
	music, err := (holdMusicSettings{}).clip(DefaultHoldTrack)
	if err != nil {
		t.Fatal(err)
	}
	expectServiceAudio(t, agent, music.pcm[:1600], false)
	accepted := reply(in, 200, "OK", "<sip:101@"+caller.conn.LocalAddr().String()+">", caller.sound())
	caller.send(accepted)
	caller.request(sip.ACK)
	sendVoiceRTP(t, caller.rtp, advertisedAudio(t, in.Body()))
	sendVoiceRTP(t, agent.rtp, advertisedAudio(t, offer.Body()))
	readForwardedRTP(t, agent.rtp)
	readForwardedRTP(t, caller.rtp)
	caller.send(caller.hangUpIncoming(in, accepted))
	caller.response(200)
	agent.send(reply(agent.request(sip.BYE), 200, "OK", "", ""))

	complete := waitCallbackState(t, store, tenant.ID, storage.SIPCallbackCompleted)
	if complete.ID != job.ID || complete.QueuedMS != job.QueuedMS {
		t.Fatal("callback lost the original queue entry")
	}
	wrapping, err := store.SIPWrapupActive(ctx, tenant.ID, agentUser.ID, time.Now().UnixMilli())
	if err != nil || !wrapping {
		t.Fatalf("callback did not trigger agent wrap-up: %v", err)
	}
	stats, err := store.SIPQueueStats(ctx, tenant.ID, job.QueuedMS, time.Now().Add(time.Second).UnixMilli())
	if err != nil || len(stats.Queues) != 1 || stats.Queues[0].Answered != 1 || stats.Queues[0].Missed != 0 ||
		stats.Queues[0].AverageWaitMS == nil || *stats.Queues[0].AverageWaitMS < 400 {
		t.Fatalf("callback was not counted once with the original wait: %+v, %v", stats, err)
	}
	newer.send(newer.dialogRequest(sip.BYE, other, otherAnswer, true))
	newer.response(200)
}

func TestSIPQueueExternalCallback(t *testing.T) {
	store := newVoiceTestStore(t)
	peer, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	s, tenant, domain := callbackTestServer(t, store)
	agent, agentUser := callbackTestPhone(t, s, store, tenant, domain, "102")
	queue := VoiceQueue{Extension: "710", Agents: []string{"102"}, WaitSeconds: 30, RequireJoin: true,
		Callback: &QueueCallbackConfig{Digit: "3", Prompt: wavePCM(tone(425, 120), 1), Trunk: "operator", Prefixes: []string{"+7495"}}}
	did := "+74951230000"
	if _, err := s.PutRouting(t.Context(), tenant.ID, RoutingPlan{
		Voice: VoiceConfig{Queues: []VoiceQueue{queue}},
		Trunks: []RoutingTrunk{{SIPTrunkConfig: config.SIPTrunkConfig{Name: "operator", Peer: peer.LocalAddr().String(),
			MediaPorts: [2]uint16{19200, 19247}, CallerID: did, Inbound: map[string]string{did: "710"}}}},
	}); err != nil {
		t.Fatal(err)
	}
	carrier := newPhone(t, s, "+78124561234", "", "")
	carrier.conn = peer
	dial := func(body string) (*sip.Request, *sip.Response) {
		in := carrier.start(sip.INVITE, "sip:"+did+"@"+s.addr.String(), "", []byte(body))
		carrier.send(in)
		answer := carrier.response(200)
		carrier.send(carrier.dialogRequest(sip.ACK, in, answer, true))
		return in, answer
	}
	outside, outsideAnswer := dial(carrier.sound())
	callbackDTMF(t, carrier, outside, outsideAnswer, "3")
	carrier.send(carrier.dialogRequest(sip.BYE, outside, outsideAnswer, true))
	carrier.response(200)
	if jobs, err := store.ListSIPQueueCallbacks(t.Context(), tenant.ID); err != nil || len(jobs) != 0 {
		t.Fatalf("number outside allowed prefixes acquired a callback: %+v, %v", jobs, err)
	}

	carrier.number = "+74954561234"
	body := strings.TrimSpace(carrier.sound()) + " 101\r\na=rtpmap:101 telephone-event/8000\r\n"
	_, ready := dial(body)
	digit := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 101, SSRC: 17}, Payload: []byte{3, 0x80, 0, 160}}
	wire, err := digit.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := carrier.rtp.WriteToUDP(wire, advertisedAudio(t, ready.Body())); err != nil {
		t.Fatal(err)
	}
	carrier.send(reply(carrier.requestWithin(sip.BYE, 10*time.Second), 200, "OK", "", ""))
	waitCallbackState(t, store, tenant.ID, storage.SIPCallbackWaiting)
	if _, err := s.ChangeQueueParticipation(t.Context(), agentUser, "710", QueueJoin); err != nil {
		t.Fatal(err)
	}
	in := agent.request(sip.INVITE)
	agent.send(reply(in, 200, "OK", "<sip:102@"+agent.conn.LocalAddr().String()+">", agent.sound()))
	agent.request(sip.ACK)
	check := carrier.request(sip.INVITE)
	if check.Recipient.User != carrier.number || check.From().Address.User != did {
		t.Fatal("callback used an unexpected trunk destination or caller ID")
	}
	carrier.send(reply(check, 486, "Busy Here", "", ""))
	carrier.request(sip.ACK)
	agent.send(reply(agent.request(sip.BYE), 200, "OK", "", ""))
	if call := waitCallbackState(t, store, tenant.ID, storage.SIPCallbackFailed); call.Reason != "busy" || call.Attempts != 1 {
		t.Fatalf("bad callback failure: %+v", call)
	}
}

func callbackDTMF(t *testing.T, phone *phone, invite *sip.Request, answer *sip.Response, digit string) {
	t.Helper()
	info := phone.dialogRequest(sip.INFO, invite, answer, true)
	info.CSeq().SeqNo++
	info.AppendHeader(sip.NewHeader("Content-Type", "application/dtmf-relay"))
	info.SetBody([]byte("Signal=" + digit + "\r\nDuration=160\r\n"))
	phone.send(info)
	phone.response(200)
}

func TestSIPQueueCallbackRecovery(t *testing.T) {
	store := newVoiceTestStore(t)
	s, tenant, domain := callbackTestServer(t, store)
	ctx := t.Context()
	caller, owner := callbackTestPhone(t, s, store, tenant, domain, "101")
	agent, agentUser := callbackTestPhone(t, s, store, tenant, domain, "102")
	queue := VoiceQueue{Extension: "710", Agents: []string{"102"}, WaitSeconds: 30, RequireJoin: true,
		Callback: &QueueCallbackConfig{Digit: "1", Prompt: wavePCM(tone(425, 120), 1)}}
	if _, err := s.PutRouting(ctx, tenant.ID, RoutingPlan{Voice: VoiceConfig{Queues: []VoiceQueue{queue}}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	waiting := storage.SIPQueueCallback{ID: "waiting", TenantID: tenant.ID, Extension: "710", Number: "101",
		UserID: owner.ID, QueuedMS: now.Add(-time.Minute).UnixMilli(), ExpiresMS: now.Add(time.Minute).UnixMilli()}
	dialing, expired := waiting, waiting
	dialing.ID, dialing.Number = "dialing", "103"
	expired.ID, expired.Number, expired.ExpiresMS = "expired", "104", now.Add(-time.Second).UnixMilli()
	for _, row := range []storage.SIPQueueCallback{waiting, dialing, expired} {
		if err := store.SaveSIPQueueCallback(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	duplicate := waiting
	duplicate.ID = "duplicate"
	if err := store.SaveSIPQueueCallback(ctx, duplicate); !errors.Is(err, storage.ErrSIPCallbackQueueFull) {
		t.Fatalf("duplicate callback was not rejected: %v", err)
	}
	if ok, err := store.BeginSIPQueueCallback(ctx, tenant.ID, dialing.ID, now.UnixMilli()); err != nil || !ok {
		t.Fatalf("cannot claim callback: %t, %v", ok, err)
	}
	if ok, err := store.BeginSIPQueueCallback(ctx, tenant.ID, dialing.ID, now.UnixMilli()); err != nil || ok {
		t.Fatalf("callback was claimed twice: %t, %v", ok, err)
	}
	s.Close()
	s = startCallbackTestServer(t, store)
	time.Sleep(500 * time.Millisecond)
	rows, err := store.ListSIPQueueCallbacks(ctx, tenant.ID)
	if err != nil || len(rows) != 3 || rows[0].ID != waiting.ID || rows[0].Status != storage.SIPCallbackWaiting {
		t.Fatalf("waiting caller was not restored: %+v, %v", rows, err)
	}
	for _, row := range rows[1:] {
		if (row.ID == dialing.ID && row.Reason != "interrupted") || (row.ID == expired.ID && row.Status != storage.SIPCallbackExpired) {
			t.Fatalf("bad recovery state: %+v", row)
		}
	}
	overview, err := s.QueueOverview(ctx, tenant.ID)
	if err != nil || len(overview) != 1 || overview[0].CallbackWaiting != 1 {
		t.Fatalf("bad recovered queue order: %+v, %v", overview, err)
	}
	for _, phone := range []*phone{caller, agent} {
		phone.server = net.UDPAddrFromAddrPort(s.addr)
		phone.authorize(phone.start(sip.REGISTER, "sip:"+phone.server.String(), "", nil), "SHA-256")
		phone.response(200)
	}
	if _, err := s.ChangeQueueParticipation(ctx, agentUser, "710", QueueJoin); err != nil {
		t.Fatal(err)
	}
	offer := agent.request(sip.INVITE)
	if offer.From().Address.User != waiting.Number {
		t.Fatalf("interrupted callback was reattempted: %q", offer.From().Address.User)
	}
	agent.send(reply(offer, 200, "OK", "<sip:102@"+agent.conn.LocalAddr().String()+">", agent.sound()))
	agent.request(sip.ACK)
	in := caller.request(sip.INVITE)
	caller.send(reply(in, 486, "Busy Here", "", ""))
	caller.request(sip.ACK)
	agent.send(reply(agent.request(sip.BYE), 200, "OK", "", ""))
}

func callbackTestServer(t *testing.T, store storage.Driver) (*Server, *storage.Tenant, *storage.Domain) {
	t.Helper()
	tenant, err := store.CreateTenant(t.Context(), "callbacks")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := store.CreateDomain(t.Context(), tenant.ID, "callbacks.test")
	if err != nil {
		t.Fatal(err)
	}
	return startCallbackTestServer(t, store), tenant, domain
}

func startCallbackTestServer(t *testing.T, store storage.Driver) *Server {
	t.Helper()
	s, err := Start(t.Context(), config.SIPConfig{Listen: "127.0.0.1:0"}, "sip.test", store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func callbackTestPhone(t *testing.T, server *Server, store storage.Driver, tenant *storage.Tenant, domain *storage.Domain, number string) (*phone, *storage.User) {
	t.Helper()
	user, err := store.CreateUser(t.Context(), &storage.User{
		TenantID: tenant.ID, DomainID: domain.ID, LocalPart: number, Email: number + "@" + domain.Name, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	secret, err := Provision(t.Context(), store, user, number)
	if err != nil {
		t.Fatal(err)
	}
	p := newPhone(t, server, number, user.Email, secret)
	p.authorize(p.start(sip.REGISTER, "sip:"+p.server.String(), "", nil), "SHA-256")
	p.response(200)
	return p, user
}

func waitCallbackState(t *testing.T, store storage.Driver, tenant, status string) storage.SIPQueueCallback {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); ; {
		rows, err := store.ListSIPQueueCallbacks(t.Context(), tenant)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 1 && rows[0].Status == status {
			return rows[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected callback status %q, got %+v", status, rows)
		}
		time.Sleep(15 * time.Millisecond)
	}
}
