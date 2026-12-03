package sipserver

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestSIPCallForwardingAndDND(t *testing.T) {
	testSIPCallForwardingAndDND(t, newVoiceTestStore(t))
}

func TestSIPCallForwardingAndDNDPostgres(t *testing.T) {
	store, _ := postgresfixture.Open(t)
	testSIPCallForwardingAndDND(t, store)
}

func testSIPCallForwardingAndDND(t *testing.T, store storage.Driver) {
	server, tenant, domain := callbackTestServer(t, store)
	caller, _ := callbackTestPhone(t, server, store, tenant, domain, "101")
	owner, ownerUser := callbackTestPhone(t, server, store, tenant, domain, "102")
	target, targetUser := callbackTestPhone(t, server, store, tenant, domain, "103")
	carrier := newPhone(t, server, "+74954561234", "", "")
	did := "+74951239000"
	plan, err := server.PutRouting(t.Context(), tenant.ID, RoutingPlan{Trunks: []RoutingTrunk{{SIPTrunkConfig: config.SIPTrunkConfig{
		Name: "test-operator", Peer: carrier.conn.LocalAddr().String(), MediaPorts: [2]uint16{19560, 19589},
		CallerID: did, Inbound: map[string]string{did: "102"},
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	line := func(user *storage.User) *storage.SIPExtension {
		t.Helper()
		line, err := store.GetSIPExtension(t.Context(), user.ID)
		if err != nil {
			t.Fatal(err)
		}
		return line
	}
	dial := func(p *phone, number string) *sip.Request {
		t.Helper()
		req := p.start(sip.INVITE, "sip:"+number+"@"+server.addr.String(), "", []byte(p.sound()))
		if p == carrier {
			p.send(req)
			return req
		}
		return p.authorize(req, "SHA-256")
	}
	expectRinging := func(from *phone, number string, to *phone) {
		t.Helper()
		req := dial(from, number)
		forwarded := to.request(sip.INVITE)
		if forwarded.Recipient.User != to.number {
			t.Fatalf("INVITE destination = %s, expected %s", forwarded.Recipient.User, to.number)
		}
		to.send(sip.NewResponseFromRequest(forwarded, 486, "Busy Here", nil))
		to.request(sip.ACK)
		rejection := from.response(486)
		from.send(from.dialogRequest(sip.ACK, req, rejection, false))
	}

	applySIPPreferenceCode(t, owner, "*72", "103", "forward_enable_ok")
	if got := line(ownerUser).ForwardUserID; got != targetUser.ID {
		t.Fatal("forwarding destination was not saved")
	}
	applySIPPreferenceCode(t, target, "*72", "102", "forward_invalid")
	if line(targetUser).ForwardUserID != "" {
		t.Fatal("reciprocal forwarding was saved")
	}
	expectRinging(caller, "102", target)
	expectRinging(carrier, did, target)

	applySIPPreferenceCode(t, target, "*78", "", "dnd_enable_ok")
	if !line(targetUser).DoNotDisturb {
		t.Fatal("DND was not saved")
	}
	req := dial(caller, "102")
	rejection := caller.response(486)
	caller.send(caller.dialogRequest(sip.ACK, req, rejection, false))

	plan.Voice.Voicemail = true
	plan, err = server.PutRouting(t.Context(), tenant.ID, plan)
	if err != nil {
		t.Fatal(err)
	}
	call := dial(carrier, did)
	answer := carrier.response(200)
	carrier.send(carrier.dialogRequest(sip.ACK, call, answer, true))
	readIVRAudio(t, carrier, 950, 10*time.Second)
	reply := carrier.dialogRequest(sip.BYE, call, answer, true)
	reply.CSeq().SeqNo++
	carrier.send(reply)
	carrier.response(200)
	plan.Voice.Voicemail = false
	if _, err := server.PutRouting(t.Context(), tenant.ID, plan); err != nil {
		t.Fatal(err)
	}

	applySIPPreferenceCode(t, target, "*79", "", "dnd_disable_ok")
	if line(targetUser).DoNotDisturb {
		t.Fatal("DND remained enabled")
	}
	expectRinging(caller, "102", target)

	applySIPPreferenceCode(t, owner, "*73", "", "forward_disable_ok")
	if line(ownerUser).ForwardUserID != "" {
		t.Fatal("forwarding remained enabled")
	}
	expectRinging(caller, "102", owner)
}

func TestSIPForwardPreferencePersistsAndRejectsConcurrentCycle(t *testing.T) {
	testSIPForwardPreferencePersistsAndRejectsConcurrentCycle(t, newVoiceTestStore(t))
}

func TestSIPForwardPreferencePersistsAndRejectsConcurrentCyclePostgres(t *testing.T) {
	store, _ := postgresfixture.Open(t)
	testSIPForwardPreferencePersistsAndRejectsConcurrentCycle(t, store)
}

func testSIPForwardPreferencePersistsAndRejectsConcurrentCycle(t *testing.T, store storage.Driver) {
	server, tenant, domain := callbackTestServer(t, store)
	_, first := callbackTestPhone(t, server, store, tenant, domain, "101")
	_, second := callbackTestPhone(t, server, store, tenant, domain, "102")
	ctx := t.Context()
	a, err := store.GetSIPExtension(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := store.GetSIPExtension(ctx, second.ID)
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	go func() { results <- store.SetSIPCallForward(ctx, a, storage.SIPForwardAlways, b.UserID) }()
	go func() { results <- store.SetSIPCallForward(ctx, b, storage.SIPForwardBusy, a.UserID) }()
	errorsSeen := []error{<-results, <-results}
	if !((errorsSeen[0] == nil && errors.Is(errorsSeen[1], storage.ErrSIPForwardLoop)) ||
		(errorsSeen[1] == nil && errors.Is(errorsSeen[0], storage.ErrSIPForwardLoop))) {
		t.Fatalf("reciprocal saves returned %v", errorsSeen)
	}
	otherTenant, err := store.CreateTenant(ctx, "another organization")
	if err != nil {
		t.Fatal(err)
	}
	otherDomain, err := store.CreateDomain(ctx, otherTenant.ID, "another.test")
	if err != nil {
		t.Fatal(err)
	}
	_, foreign := callbackTestPhone(t, server, store, otherTenant, otherDomain, "103")
	if err := store.SetSIPCallForward(ctx, a, storage.SIPForwardNoAnswer, foreign.ID); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("forwarding to another tenant returned %v", err)
	}

	current, err := store.GetSIPExtension(ctx, a.UserID)
	if err != nil {
		t.Fatal(err)
	}
	if current.ForwardUserID == "" {
		current, err = store.GetSIPExtension(ctx, b.UserID)
		if err != nil {
			t.Fatal(err)
		}
	}
	expected := current
	if expected.ForwardUserID == "" && expected.ForwardBusyUserID == "" {
		t.Fatal("neither condition was stored")
	}
	if err := store.SetSIPDoNotDisturb(ctx, current, true); err != nil {
		t.Fatal(err)
	}
	server.Close()
	reloaded := startCallbackTestServer(t, store)
	line, err := reloaded.findExtension(ctx, current.TenantID, current.Number)
	if err != nil || line.ForwardUserID != expected.ForwardUserID || line.ForwardBusyUserID != expected.ForwardBusyUserID || !line.DoNotDisturb {
		t.Fatalf("settings lost on restart: %+v, %v", line, err)
	}
}

func TestSIPCallPreferenceVoiceClips(t *testing.T) {
	for _, language := range notificationLanguages {
		for _, voice := range notificationVoices {
			for _, name := range strings.Fields("forward_prompt forward_enable_ok forward_disable_ok forward_invalid dnd_enable_ok dnd_disable_ok call_preference_failed") {
				audio, err := clockAnnouncement(language, voice, []string{name})
				if err != nil || len(audio) < 800 {
					t.Errorf("%s/%s/%s: %d bytes, %v", language, voice, name, len(audio), err)
				}
			}
		}
	}
}

func applySIPPreferenceCode(t *testing.T, p *phone, code, number, prompt string) {
	t.Helper()
	invite, answer := dialVoiceService(p, code, p.sound())
	if number != "" {
		readDialServiceRTP(t, p, time.Now().Add(2*time.Second))
		for i, digit := range number + "#" {
			info := p.dialogRequest(sip.INFO, invite, answer, true)
			info.CSeq().SeqNo += uint32(i + 1)
			info.AppendHeader(sip.NewHeader("Content-Type", "application/dtmf-relay"))
			info.SetBody([]byte("Signal=" + string(digit) + "\r\nDuration=160\r\n"))
			p.send(info)
			p.response(200)
		}
	}
	audio, err := clockAnnouncement("ru", "female", []string{prompt})
	if err != nil {
		t.Fatal(err)
	}
	expectServiceAudio(t, p, audio, number != "")
	bye := p.request(sip.BYE)
	p.send(sip.NewResponseFromRequest(bye, 200, "OK", nil))
}
