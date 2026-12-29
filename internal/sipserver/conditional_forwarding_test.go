package sipserver

import (
	"fmt"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestSIPConditionalForwarding(t *testing.T) {
	testSIPConditionalForwarding(t, newVoiceTestStore(t))
}

func TestSIPConditionalForwardingPostgres(t *testing.T) {
	store, _ := postgresfixture.Open(t)
	testSIPConditionalForwarding(t, store)
}

func testSIPConditionalForwarding(t *testing.T, store storage.Driver) {
	server, tenant, domain := callbackTestServer(t, store)
	caller, callerUser := callbackTestPhone(t, server, store, tenant, domain, "101")
	line, owner := callbackTestPhone(t, server, store, tenant, domain, "102")
	busyTarget, busyUser := callbackTestPhone(t, server, store, tenant, domain, "103")
	noAnswerTarget, noAnswerUser := callbackTestPhone(t, server, store, tenant, domain, "104")
	carrier := newPhone(t, server, "+74954561234", "", "")
	did := "+74951239000"
	_, err := server.PutRouting(t.Context(), tenant.ID, RoutingPlan{Trunks: []RoutingTrunk{{SIPTrunkConfig: config.SIPTrunkConfig{
		Name: "test-operator", Peer: carrier.conn.LocalAddr().String(), MediaPorts: [2]uint16{19560, 19589},
		CallerID: did, Inbound: map[string]string{did: "102"},
	}}}, Voice: VoiceConfig{Menus: []VoiceMenu{
		{Extension: "700", Options: map[string]string{"1": "102"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	dial := func(from *phone, number string) *sip.Request {
		t.Helper()
		req := from.start(sip.INVITE, "sip:"+number+"@"+server.addr.String(), "", []byte(from.sound()))
		if from == carrier {
			from.send(req)
			return req
		}
		return from.authorize(req, "SHA-256")
	}
	attempt := func(p *phone, status int) {
		t.Helper()
		invite := p.request(sip.INVITE)
		if invite.Recipient.User != p.number {
			t.Fatalf("INVITE destination %s, expected %s", invite.Recipient.User, p.number)
		}
		p.send(sip.NewResponseFromRequest(invite, status, fmt.Sprintf("Test %d", status), nil))
		p.request(sip.ACK)
	}
	finish := func(p *phone, req *sip.Request, status int) {
		t.Helper()
		answer := p.response(status)
		p.send(p.dialogRequest(sip.ACK, req, answer, false))
	}
	preferences := func(busy, noAnswer string) {
		t.Helper()
		got, err := store.GetSIPExtension(t.Context(), owner.ID)
		if err != nil || got.ForwardBusyUserID != busy || got.ForwardNoAnswerUserID != noAnswer || got.ForwardUserID != "" {
			t.Fatalf("unexpected call preferences %+v: %v", got, err)
		}
	}

	applySIPPreferenceCode(t, line, "*90", "103", "forward_enable_ok")
	applySIPPreferenceCode(t, line, "*52", "104", "forward_enable_ok")
	preferences(busyUser.ID, noAnswerUser.ID)

	req := dial(caller, "102")
	attempt(line, 486)
	attempt(busyTarget, 603)
	finish(caller, req, 603)

	req = dial(carrier, did)
	attempt(line, 480)
	attempt(noAnswerTarget, 603)
	finish(carrier, req, 603)

	if !server.reserve("", owner.ID) {
		t.Fatal("cannot simulate a busy line")
	}
	req = dial(caller, "102")
	attempt(busyTarget, 603)
	finish(caller, req, 603)
	server.releaseUser(owner.ID)

	// A direct IVR transfer follows the same preference routing.
	req = dial(caller, "700")
	answer := caller.response(200)
	caller.send(caller.dialogRequest(sip.ACK, req, answer, true))
	callbackDTMF(t, caller, req, answer, "1")
	attempt(line, 486)
	attempt(busyTarget, 603)
	bye := caller.request(sip.BYE)
	caller.send(sip.NewResponseFromRequest(bye, 200, "OK", nil))
	// The IVR releases the caller only after processing the BYE response.
	waitSIPIdle(t, server, callerUser.ID)

	// A deliberate rejection does not activate either condition.
	req = dial(caller, "102")
	attempt(line, 603)
	finish(caller, req, 603)

	applySIPPreferenceCode(t, line, "*91", "", "forward_disable_ok")
	preferences("", noAnswerUser.ID)
	req = dial(caller, "102")
	attempt(line, 486)
	finish(caller, req, 486)

	applySIPPreferenceCode(t, line, "*53", "", "forward_disable_ok")
	preferences("", "")
	req = dial(caller, "102")
	attempt(line, 480)
	finish(caller, req, 480)
}

func TestSIPConditionalNoAnswerTimerCancelsOriginalLeg(t *testing.T) {
	store := newVoiceTestStore(t)
	server, tenant, domain := callbackTestServer(t, store)
	caller, _ := callbackTestPhone(t, server, store, tenant, domain, "101")
	original, owner := callbackTestPhone(t, server, store, tenant, domain, "102")
	target, targetUser := callbackTestPhone(t, server, store, tenant, domain, "103")
	line, err := store.GetSIPExtension(t.Context(), owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetSIPCallForward(t.Context(), line, storage.SIPForwardNoAnswer, targetUser.ID); err != nil {
		t.Fatal(err)
	}
	req := caller.authorize(caller.start(sip.INVITE, "sip:102@"+server.addr.String(), "", []byte(caller.sound())), "SHA-256")
	originalLeg := original.request(sip.INVITE)
	started := time.Now()
	original.send(sip.NewResponseFromRequest(originalLeg, 180, "Ringing", nil))
	caller.response(180)
	cancel := original.requestWithin(sip.CANCEL, conditionalRingTimeout+4*time.Second)
	if time.Since(started) < conditionalRingTimeout-2*time.Second {
		t.Fatal("original line stopped ringing too soon")
	}
	original.send(sip.NewResponseFromRequest(cancel, 200, "OK", nil))
	original.send(sip.NewResponseFromRequest(originalLeg, 487, "Request Terminated", nil))
	original.request(sip.ACK)
	forwarded := target.request(sip.INVITE)
	if forwarded.Recipient.User != "103" {
		t.Fatalf("unexpected forwarded destination: %s", forwarded.Recipient.User)
	}
	contact := "<sip:103@" + target.conn.LocalAddr().String() + ">"
	target.send(reply(forwarded, 200, "OK", contact, target.sound()))
	target.request(sip.ACK)
	answer := caller.response(200)
	caller.send(caller.dialogRequest(sip.ACK, req, answer, true))
	sendVoiceRTP(t, target.rtp, advertisedAudio(t, forwarded.Body()))
	readForwardedRTP(t, caller.rtp)
	sendVoiceRTP(t, caller.rtp, advertisedAudio(t, answer.Body()))
	readForwardedRTP(t, target.rtp)
	bye := caller.dialogRequest(sip.BYE, req, answer, true)
	bye.CSeq().SeqNo++
	caller.send(bye)
	caller.response(200)
	target.send(reply(target.request(sip.BYE), 200, "OK", "", ""))
}
