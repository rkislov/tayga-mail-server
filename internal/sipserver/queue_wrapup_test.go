package sipserver

import (
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestQueueWrapupAndLongestIdle(t *testing.T) { checkQueueWrapup(t, newVoiceTestStore(t)) }
func TestQueueWrapupAndLongestIdlePostgres(t *testing.T) {
	store, _ := postgresfixture.Open(t)
	checkQueueWrapup(t, store)
}

func checkQueueWrapup(t *testing.T, store storage.Driver) {
	ctx := t.Context()
	tenant, err := store.CreateTenant(ctx, "wrapup-office")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := store.CreateDomain(ctx, tenant.ID, "wrap.test")
	if err != nil {
		t.Fatal(err)
	}
	s, err := Start(ctx, config.SIPConfig{Listen: "127.0.0.1:0"}, "sip.test", store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	login := func(name, extension string) (*storage.User, *phone) {
		t.Helper()
		user, err := store.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: name + "@wrap.test", LocalPart: name, Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		password, err := Provision(ctx, store, user, extension)
		if err != nil {
			t.Fatal(err)
		}
		p := newPhone(t, s, extension, user.Email, password)
		p.authorize(p.start(sip.REGISTER, "sip:"+p.server.String(), "", nil), "SHA-256")
		p.response(200)
		return user, p
	}
	customer, caller := login("customer", "101")
	firstUser, first := login("first", "102")
	secondUser, second := login("second", "103")
	_, err = s.PutRouting(ctx, tenant.ID, RoutingPlan{Voice: VoiceConfig{Queues: []VoiceQueue{
		{Extension: "710", Agents: []string{"102", "103"}, WaitSeconds: 15, WrapSeconds: 45, Strategy: "longest_idle"},
		{Extension: "720", Agents: []string{"102", "103"}, WaitSeconds: 15},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	call := func(target string, winner *phone, winnerID string) {
		t.Helper()
		requested := caller.authorize(caller.start(sip.INVITE, "sip:"+target+"@"+caller.server.String(), "", []byte(caller.sound())), "SHA-256")
		accepted := caller.response(200)
		caller.send(caller.dialogRequest(sip.ACK, requested, accepted, true))
		invite := winner.request(sip.INVITE)
		winner.send(reply(invite, 200, "OK", "<sip:"+winner.number+"@"+winner.conn.LocalAddr().String()+">", winner.sound()))
		winner.request(sip.ACK)
		deadline := time.Now().Add(2 * time.Second)
		for {
			s.queueMu.Lock()
			talking := s.talking[winnerID] > 0
			s.queueMu.Unlock()
			if talking {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("agent's call never became active")
			}
			time.Sleep(10 * time.Millisecond)
		}
		caller.send(caller.dialogRequest(sip.BYE, requested, accepted, true))
		caller.response(200)
		winner.send(reply(winner.request(sip.BYE), 200, "OK", "", ""))
		waitSIPIdle(t, s, customer.ID)
		waitSIPIdle(t, s, winnerID)
	}
	call("710", first, firstUser.ID)
	overview, err := s.QueueOverview(ctx, tenant.ID)
	if err != nil || len(overview) != 2 || !overview[0].Agents[0].WrappingUp || !overview[1].Agents[0].WrappingUp {
		t.Fatalf("wrap-up not visible in both queues: %+v %v", overview, err)
	}
	call("720", second, secondUser.ID)
	calls, err := store.ListSIPWrapups(ctx, tenant.ID, firstUser.ID)
	if err != nil || len(calls) != 1 || calls[0].Caller != "101" || calls[0].Queue != "710" {
		t.Fatalf("invalid post-call task: %+v %v", calls, err)
	}
	id := calls[0].CallID
	if err := store.CompleteSIPWrapup(ctx, tenant.ID, secondUser.ID, id, "other", "attempt to edit", time.Now().UnixMilli()); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("another operator could edit results: %v", err)
	}
	if err := store.CompleteSIPWrapup(ctx, tenant.ID, firstUser.ID, id, "resolved", "Caller issue solved", time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	active, err := store.SIPWrapupActive(ctx, tenant.ID, firstUser.ID, time.Now().UnixMilli())
	if err != nil || active {
		t.Fatalf("still in wrap-up: %v %v", active, err)
	}
	calls, err = store.ListSIPWrapups(ctx, tenant.ID, "")
	if err != nil || len(calls) != 1 || calls[0].Outcome != "resolved" || calls[0].Note != "Caller issue solved" {
		t.Fatalf("invalid saved result: %+v %v", calls, err)
	}
	// Put the most recently active agent first in the static configuration.
	plan, err := s.GetRouting(ctx, tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	plan.Voice.Queues[0].Agents = []string{"103", "102"}
	if _, err := s.PutRouting(ctx, tenant.ID, plan); err != nil {
		t.Fatal(err)
	}
	call("710", first, firstUser.ID)
}
