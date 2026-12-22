package sipserver

import (
	"errors"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestSIPCallbackRetries(t *testing.T) { checkCallbackRetries(t, newVoiceTestStore(t)) }
func TestSIPCallbackRetriesPostgres(t *testing.T) {
	st, _ := postgresfixture.Open(t)
	checkCallbackRetries(t, st)
}

func checkCallbackRetries(t *testing.T, st storage.Driver) {
	ctx := t.Context()
	s, tenant, domain := callbackTestServer(t, st)
	agent, _ := callbackTestPhone(t, s, st, tenant, domain, "102")
	primary, backup := newPhone(t, s, "a", "", ""), newPhone(t, s, "b", "", "")
	q := VoiceQueue{Extension: "710", Agents: []string{"102"}, WaitSeconds: 30, Callback: &QueueCallbackConfig{Digit: "1", Trunk: "a", Prefixes: []string{"+7495"}, MaxAttempts: 2, RetrySeconds: 5}}
	configureBackup(t, s, tenant.ID, primary, backup, &q)
	now := time.Now()
	row := storage.SIPQueueCallback{ID: storage.NewID(), TenantID: tenant.ID, Extension: q.Extension, Number: "+74955551234", QueuedMS: now.UnixMilli(), ExpiresMS: now.Add(time.Minute).UnixMilli()}
	setCallbackPolicy(&row, q.Callback)
	if err := st.SaveSIPQueueCallback(ctx, row); err != nil {
		t.Fatal(err)
	}
	// Start from a persisted queue entry, like a process restart.
	s.Close()
	s = startCallbackTestServer(t, st)
	agent = newPhone(t, s, "102", agent.email, agent.pass)
	primary.server, backup.server = agent.server, agent.server
	agent.authorize(agent.start(sip.REGISTER, "sip:"+s.addr.String(), "", nil), "SHA-256")
	agent.response(200)
	answerAgent := func() *sip.Request {
		t.Helper()
		req := agent.requestWithin(sip.INVITE, 8*time.Second)
		agent.send(reply(req, 200, "OK", "<sip:102@"+agent.conn.LocalAddr().String()+">", agent.sound()))
		agent.request(sip.ACK)
		return req
	}
	answerAgent()
	first := primary.request(sip.INVITE)
	busy := time.Now()
	primary.send(reply(first, 486, "Busy Here", "", ""))
	primary.request(sip.ACK)
	agent.send(reply(agent.request(sip.BYE), 200, "OK", "", ""))
	delayed := waitCallbackState(t, st, tenant.ID, storage.SIPCallbackWaiting)
	if delayed.NextMS < busy.Add(5*time.Second).UnixMilli() || delayed.Attempts != 1 || delayed.Reason != "busy" {
		t.Fatalf("bad schedule %+v", delayed)
	}
	if ok, err := st.BeginSIPQueueCallback(ctx, tenant.ID, row.ID, busy.UnixMilli()); err != nil || ok {
		t.Fatalf("early claim %v, %v", ok, err)
	}
	s.queueMu.Lock()
	n := len(s.queueWaiting[queueKey{tenant.ID, q.Extension}])
	s.queueMu.Unlock()
	if n != 0 {
		t.Fatal("waiting retry blocked a live caller")
	}
	s.Close()
	s = startCallbackTestServer(t, st)
	agent = newPhone(t, s, "102", agent.email, agent.pass)
	primary.server, backup.server = agent.server, agent.server
	agent.authorize(agent.start(sip.REGISTER, "sip:"+s.addr.String(), "", nil), "SHA-256")
	agent.response(200)
	req := answerAgent()
	if time.Now().UnixMilli() < delayed.NextMS {
		t.Fatal("early redial after restart")
	}
	second := primary.request(sip.INVITE)
	primary.send(reply(second, 503, "Unavailable", "", ""))
	primary.request(sip.ACK)
	third := backup.request(sip.INVITE)
	if third.From().Address.User != "+74951230002" || third.Recipient.User != row.Number {
		t.Fatal("bad callback failover destination")
	}
	if port := advertisedAudio(t, third.Body()).Port; port < 19350 || port > 19399 {
		t.Fatalf("backup SDP still uses primary trunk port %d", port)
	}
	ok := reply(third, 200, "OK", "<sip:"+row.Number+"@"+backup.conn.LocalAddr().String()+">", backup.sound())
	backup.send(ok)
	backup.request(sip.ACK)
	sendVoiceRTP(t, backup.rtp, advertisedAudio(t, third.Body()))
	sendVoiceRTP(t, agent.rtp, advertisedAudio(t, req.Body()))
	readForwardedRTP(t, agent.rtp)
	readForwardedRTP(t, backup.rtp)
	backup.send(backup.hangUpIncoming(third, ok))
	backup.response(200)
	agent.send(reply(agent.request(sip.BYE), 200, "OK", "", ""))
	done := waitCallbackState(t, st, tenant.ID, storage.SIPCallbackCompleted)
	if done.Attempts != 2 || done.NextMS != 0 || done.ID != row.ID || done.QueuedMS != row.QueuedMS {
		t.Fatal("wrong final callback state", done)
	}
	stats, err := st.SIPQueueStats(ctx, tenant.ID, row.QueuedMS, time.Now().Add(time.Second).UnixMilli())
	if err != nil || len(stats.Queues) != 1 || stats.Queues[0].Answered != 1 || stats.Queues[0].Missed != 0 {
		t.Fatalf("double accounting %+v %v", stats, err)
	}
	if err = s.ControlCallback(ctx, tenant.ID, row.ID, "redial"); !errors.Is(err, ErrCallbackChanged) {
		t.Fatal("completed callback allowed redial", err)
	}
}

func TestSIPCallbackControl(t *testing.T) {
	st := newVoiceTestStore(t)
	ctx := t.Context()
	s, tenant, domain := callbackTestServer(t, st)
	_, user := callbackTestPhone(t, s, st, tenant, domain, "101")
	q := VoiceQueue{Extension: "710", Agents: []string{"102"}, RequireJoin: true, WaitSeconds: 30, Callback: &QueueCallbackConfig{Digit: "1", MaxAttempts: 2, RetrySeconds: 30}}
	if _, err := s.PutRouting(ctx, tenant.ID, RoutingPlan{Voice: VoiceConfig{Queues: []VoiceQueue{q}}}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	now := time.Now()
	row := storage.SIPQueueCallback{ID: storage.NewID(), TenantID: tenant.ID, Extension: q.Extension, Number: user.LocalPart, UserID: user.ID, QueuedMS: now.UnixMilli(), ExpiresMS: now.Add(time.Minute).UnixMilli()}
	setCallbackPolicy(&row, q.Callback)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.SaveSIPQueueCallback(ctx, row))
	claimed, err := st.BeginSIPQueueCallback(ctx, tenant.ID, row.ID, now.UnixMilli())
	must(err)
	if !claimed {
		t.Fatal("not claimed")
	}
	row.Attempts = 1
	changed, err := st.RescheduleSIPQueueCallback(ctx, row, "dialing", "busy", now.Add(30*time.Second).UnixMilli())
	must(err)
	if !changed {
		t.Fatal("not rescheduled")
	}
	s = startCallbackTestServer(t, st)
	if err := s.ControlCallback(ctx, "another", row.ID, "cancel"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatal("cross tenant control", err)
	}
	must(s.ControlCallback(ctx, tenant.ID, row.ID, "now"))
	if err := s.ControlCallback(ctx, tenant.ID, row.ID, "now"); !errors.Is(err, ErrCallbackChanged) {
		t.Fatal("duplicate now", err)
	}
	must(s.ControlCallback(ctx, tenant.ID, row.ID, "cancel"))
	got, err := st.GetSIPQueueCallback(ctx, tenant.ID, row.ID)
	must(err)
	if got.Status != storage.SIPCallbackCancelled || got.NextMS != 0 {
		t.Fatal("cancel failed", got)
	}
	if ok, e := st.BeginSIPQueueCallback(ctx, tenant.ID, row.ID, now.UnixMilli()); ok || e != nil {
		t.Fatal("cancelled call claimed")
	}
	row.ID = storage.NewID()
	must(st.SaveSIPQueueCallback(ctx, row))
	must(st.EndSIPQueueCallback(ctx, storage.SIPQueueCall{ID: row.ID, TenantID: tenant.ID, Extension: q.Extension, QueuedAtMS: row.QueuedMS}, nil, "waiting", "failed", "busy", now.UnixMilli()))
	must(s.ControlCallback(ctx, tenant.ID, row.ID, "redial"))
	rows, err := st.ListSIPQueueCallbacks(ctx, tenant.ID)
	must(err)
	if len(rows) != 3 || rows[0].ParentID != row.ID || rows[0].MaxAttempts != 1 || rows[0].Number != row.Number {
		t.Fatal("wrong manual retry", rows)
	}
	must(s.ControlCallback(ctx, tenant.ID, rows[0].ID, "cancel"))
	if err := s.ControlCallback(ctx, tenant.ID, row.ID, "redial"); !errors.Is(err, ErrCallbackChanged) {
		t.Fatal("manual request replay", err)
	}
}

func TestSIPCallbackAttemptLimit(t *testing.T) {
	ctx := t.Context()
	st := newVoiceTestStore(t)
	s, tenant, domain := callbackTestServer(t, st)
	_, caller := callbackTestPhone(t, s, st, tenant, domain, "101")
	q := VoiceQueue{Extension: "710", Agents: []string{"102"}, WaitSeconds: 30, Callback: &QueueCallbackConfig{Digit: "1", MaxAttempts: 2, RetrySeconds: 60}}
	if _, err := s.PutRouting(ctx, tenant.ID, RoutingPlan{Voice: VoiceConfig{Queues: []VoiceQueue{q}}}); err != nil {
		t.Fatal(err)
	}
	if !s.reserve("", caller.ID) {
		t.Fatal("cannot make line busy")
	}
	defer s.releaseUser(caller.ID)
	row := storage.SIPQueueCallback{ID: storage.NewID(), UserID: caller.ID, Number: "101", TenantID: tenant.ID, Extension: q.Extension, QueuedMS: time.Now().UnixMilli(), ExpiresMS: time.Now().Add(5 * time.Minute).UnixMilli()}
	setCallbackPolicy(&row, q.Callback)
	if err := st.SaveSIPQueueCallback(ctx, row); err != nil {
		t.Fatal(err)
	}
	job := &queueCallback{SIPQueueCallback: row, agents: map[string]storage.SIPQueueCallAgent{}, ready: true, running: true}
	s.queueMu.Lock()
	s.callbacks[row.ID] = job
	s.appendWaitingCallback(job)
	s.queueMu.Unlock()
	s.runQueueCallback(ctx, job)
	delayed := waitCallbackState(t, st, tenant.ID, storage.SIPCallbackWaiting)
	if delayed.NextMS == 0 || delayed.Attempts != 1 {
		t.Fatal("missing scheduled retry", delayed)
	}
	if err := s.ControlCallback(ctx, tenant.ID, row.ID, "now"); err != nil {
		t.Fatal(err)
	}
	final := waitCallbackState(t, st, tenant.ID, storage.SIPCallbackFailed)
	if final.Attempts != 2 || final.NextMS != 0 || final.Reason != "busy" {
		t.Fatalf("bad retry limit %+v", final)
	}
	if claimed, err := st.BeginSIPQueueCallback(ctx, tenant.ID, row.ID, time.Now().UnixMilli()); err != nil || claimed {
		t.Fatal("third dial permitted")
	}
}
