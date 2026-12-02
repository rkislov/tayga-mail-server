package sipserver

import (
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestSIPQueueParticipation(t *testing.T) { testSIPQueueParticipation(t, newVoiceTestStore(t)) }

func TestSIPQueueParticipationPostgres(t *testing.T) {
	st, _ := postgresfixture.Open(t)
	testSIPQueueParticipation(t, st)
}

func testSIPQueueParticipation(t *testing.T, st storage.Driver) {
	ctx := t.Context()
	tenant, err := st.CreateTenant(ctx, "queue-office")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := st.CreateDomain(ctx, tenant.ID, "queue.test")
	if err != nil {
		t.Fatal(err)
	}
	start := func() *Server {
		t.Helper()
		s, err := Start(ctx, config.SIPConfig{Listen: "127.0.0.1:0"}, "sip.test", st, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}
	s := start()
	account := func(name, extension string) (*storage.User, *phone) {
		t.Helper()
		user, err := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, LocalPart: name, Email: name + "@queue.test", Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		pass, err := Provision(ctx, st, user, extension)
		if err != nil {
			t.Fatal(err)
		}
		p := newPhone(t, s, extension, user.Email, pass)
		p.authorize(p.start(sip.REGISTER, "sip:"+p.server.String(), "", nil), "SHA-256")
		p.response(200)
		return user, p
	}
	callerUser, caller := account("caller", "101")
	agentUser, agent := account("agent", "102")
	_, second := account("second", "103")
	plan, err := s.PutRouting(ctx, tenant.ID, RoutingPlan{Voice: VoiceConfig{Queues: []VoiceQueue{
		{Extension: "710", Agents: []string{"102"}, WaitSeconds: 30, RequireJoin: true},
		{Extension: "720", Agents: []string{"102"}, WaitSeconds: 30},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	assertStatus := func(server *Server, joined, paused bool) {
		t.Helper()
		got, err := server.QueueParticipation(ctx, agentUser)
		want := []QueueParticipation{
			{Extension: "710", SIPQueueMembership: storage.SIPQueueMembership{Joined: joined, Paused: paused}},
			{Extension: "720", SIPQueueMembership: storage.SIPQueueMembership{Joined: true}},
		}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("queue participation: got %+v, want %+v, err %v", got, want, err)
		}
	}
	awaitOverview := func(waiting int, joined, paused, ringing, talking bool) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		want := SupervisorAgent{
			QueueParticipation: QueueParticipation{Extension: "102", SIPQueueMembership: storage.SIPQueueMembership{Joined: joined, Paused: paused}},
			Name:               agentUser.Email, Provisioned: true, Ringing: ringing, Talking: talking,
		}
		for {
			got, err := s.QueueOverview(ctx, tenant.ID)
			if err != nil || len(got) != 2 || got[0].Extension != "710" || len(got[0].Agents) != 1 || len(got[1].Agents) != 1 {
				t.Fatalf("bad queue overview: %+v, %v", got, err)
			}
			if got[0].Waiting == waiting && got[0].Agents[0] == want && got[1].Waiting == 0 &&
				got[1].Agents[0].Talking == talking && !got[1].Agents[0].Paused {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("queue overview: got %+v, want waiting %d and operator %+v", got, waiting, want)
			}
			time.Sleep(15 * time.Millisecond)
		}
	}
	action := func(p *phone, code string, status int) (*sip.Request, *sip.Response) {
		t.Helper()
		req := p.authorize(p.start(sip.INVITE, "sip:"+code+"@"+s.addr.String(), "", []byte(p.sound())), "SHA-256")
		res := p.response(status)
		p.send(p.dialogRequest(sip.ACK, req, res, status == 200))
		return req, res
	}
	change := func(action QueueAction) {
		t.Helper()
		if _, err := s.ChangeQueueParticipation(ctx, agentUser, "710", action); err != nil {
			t.Fatal(err)
		}
	}
	code := func(number string) *sip.Request {
		t.Helper()
		dial, _ := action(agent, number, 200)
		var incoming *sip.Request
		for {
			msg := agent.receive()
			req, ok := msg.(*sip.Request)
			if ok && req.Method == sip.BYE && *req.CallID() == *dial.CallID() {
				agent.send(reply(req, 200, "OK", "", ""))
				return incoming
			}
			if !ok || req.Method != sip.INVITE {
				t.Fatalf("unexpected SIP message after queue code: %s", msg)
			}
			incoming = req
			agent.send(reply(req, 180, "Ringing", "", ""))
		}
	}
	assertStatus(s, false, false)
	if _, err := s.ChangeQueueParticipation(ctx, callerUser, "710", QueueJoin); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("unassigned browser user changed a queue: %v", err)
	}
	if _, err := s.ChangeQueueParticipation(ctx, agentUser, "710", QueuePause); !errors.Is(err, ErrQueueNotJoined) {
		t.Fatalf("unjoined agent could pause: %v", err)
	}
	action(caller, "*81710", 404)
	call, answer := action(caller, "710", 200)
	secondCall, secondAnswer := action(second, "710", 200)
	awaitOverview(2, false, false, false, false)
	if _, err := s.PutRouting(ctx, tenant.ID, plan); err != nil {
		t.Fatal(err)
	}
	awaitOverview(2, false, false, false, false)
	second.send(second.dialogRequest(sip.BYE, secondCall, secondAnswer, true))
	second.response(200)
	awaitOverview(1, false, false, false, false)
	invite := code("*81710")
	if invite == nil {
		invite = agent.request(sip.INVITE)
		agent.send(reply(invite, 180, "Ringing", "", ""))
	}
	assertStatus(s, true, false)
	awaitOverview(1, true, false, true, false)
	change(QueuePause)
	cancel := agent.request(sip.CANCEL)
	agent.send(reply(cancel, 200, "OK", "", ""))
	agent.send(reply(invite, 487, "Request Terminated", "", ""))
	agent.request(sip.ACK)
	assertStatus(s, true, true)
	awaitOverview(1, true, true, false, false)
	buf := make([]byte, 4096)
	if err := agent.conn.SetReadDeadline(time.Now().Add(450 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := agent.conn.ReadFromUDP(buf); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("paused agent received a call: %v", err)
	}

	contact := "<sip:102@" + agent.conn.LocalAddr().String() + ">"
	invite = code("*84710")
	if invite == nil {
		invite = agent.request(sip.INVITE)
		agent.send(reply(invite, 180, "Ringing", "", ""))
	}
	assertStatus(s, true, false)
	change(QueueLeave)
	cancel = agent.request(sip.CANCEL)
	agent.send(reply(cancel, 200, "OK", "", ""))
	agent.send(reply(invite, 200, "OK", contact, agent.sound()))
	agent.request(sip.ACK)
	agent.send(reply(agent.request(sip.BYE), 200, "OK", "", ""))

	change(QueueJoin)
	invite = agent.request(sip.INVITE)
	agent.send(reply(invite, 200, "OK", contact, agent.sound()))
	agent.request(sip.ACK)
	awaitOverview(0, true, false, false, true)
	if incoming := code("*83710"); incoming != nil {
		t.Fatal("paused agent received another offer during an established call")
	}
	assertStatus(s, true, true)
	awaitOverview(0, true, true, false, true)
	sendVoiceRTP(t, agent.rtp, advertisedAudio(t, invite.Body()))
	readForwardedRTP(t, caller.rtp)
	sendVoiceRTP(t, caller.rtp, advertisedAudio(t, answer.Body()))
	readForwardedRTP(t, agent.rtp)
	caller.send(caller.dialogRequest(sip.BYE, call, answer, true))
	caller.response(200)
	agent.send(reply(agent.request(sip.BYE), 200, "OK", "", ""))
	awaitOverview(0, true, true, false, false)

	// A direct call still reaches the paused operator and appears in both queues.
	waitSIPIdle(t, s, agentUser.ID)
	direct := second.authorize(second.start(sip.INVITE, "sip:102@"+s.addr.String(), "", []byte(second.sound())), "SHA-256")
	invite = agent.request(sip.INVITE)
	agent.send(reply(invite, 200, "OK", contact, agent.sound()))
	agent.request(sip.ACK)
	directAnswer := second.response(200)
	second.send(second.dialogRequest(sip.ACK, direct, directAnswer, true))
	awaitOverview(0, true, true, false, true)
	second.send(second.dialogRequest(sip.BYE, direct, directAnswer, true))
	second.response(200)
	agent.send(reply(agent.request(sip.BYE), 200, "OK", "", ""))

	waitSIPIdle(t, s, callerUser.ID)
	waitSIPIdle(t, s, agentUser.ID)
	from, to := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	checkStats := func(queueMissed, agentMissed int64) {
		t.Helper()
		stats, err := s.QueueStats(ctx, tenant.ID, from, to)
		if err != nil || len(stats.Queues) != 2 || len(stats.Agents) != 1 {
			t.Fatalf("bad queue stats: %+v, %v", stats, err)
		}
		queue, operator := stats.Queues[0], stats.Agents[0]
		if queue.Extension != "710" || queue.Answered != 1 || queue.Missed != queueMissed ||
			stats.Queues[1].Answered+stats.Queues[1].Missed != 0 || operator.Extension != "102" ||
			operator.Answered != 1 || operator.Missed != agentMissed {
			t.Fatalf("unexpected queue and operator counts: %+v", stats)
		}
		if queue.AverageWaitMS == nil || *queue.AverageWaitMS < 400 ||
			queue.AverageTalkMS == nil || *queue.AverageTalkMS < 200 ||
			operator.AverageWaitMS == nil || *operator.AverageWaitMS != *queue.AverageWaitMS ||
			operator.AverageTalkMS == nil || *operator.AverageTalkMS != *queue.AverageTalkMS {
			t.Fatalf("incorrect wait or talk time: queue %+v, operator %+v", queue, operator)
		}
	}
	checkStats(1, 0)
	s.Close()
	s = start()
	checkStats(1, 0)
	assertStatus(s, true, true)
	awaitOverview(0, true, true, false, false)
	change(QueueLeave)
	assertStatus(s, false, false)
	change(QueueJoin)
	assertStatus(s, true, false)

	for _, p := range []*phone{caller, agent} {
		p.server = net.UDPAddrFromAddrPort(s.addr)
		p.authorize(p.start(sip.REGISTER, "sip:"+p.server.String(), "", nil), "SHA-256")
		p.response(200)
	}
	rejected, queued := action(caller, "710", 200)
	for range 2 {
		invite := agent.request(sip.INVITE)
		agent.send(reply(invite, 603, "Decline", "", ""))
		agent.request(sip.ACK)
	}
	caller.send(caller.dialogRequest(sip.BYE, rejected, queued, true))
	caller.response(200)
	waitSIPIdle(t, s, callerUser.ID)
	checkStats(2, 1)

	plan, err = s.GetRouting(ctx, tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	plan.Voice.Queues[0].WaitSeconds = 5
	if _, err := s.PutRouting(ctx, tenant.ID, plan); err != nil {
		t.Fatal(err)
	}
	action(caller, "710", 200)
	invite = agent.request(sip.INVITE)
	agent.send(reply(invite, 180, "Ringing", "", ""))
	// The test phone waits at most four seconds for a SIP message.
	time.Sleep(2 * time.Second)
	cancel = agent.request(sip.CANCEL)
	agent.send(reply(cancel, 200, "OK", "", ""))
	agent.send(reply(invite, 487, "Request Terminated", "", ""))
	agent.request(sip.ACK)
	caller.send(reply(caller.request(sip.BYE), 200, "OK", "", ""))
	waitSIPIdle(t, s, callerUser.ID)
	checkStats(3, 2)
}
