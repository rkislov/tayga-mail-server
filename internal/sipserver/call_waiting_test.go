package sipserver

import (
	"testing"

	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestSIPCallWaiting(t *testing.T) {
	testSIPCallWaiting(t, newVoiceTestStore(t))
}

func TestSIPCallWaitingPostgres(t *testing.T) {
	store, _ := postgresfixture.Open(t)
	testSIPCallWaiting(t, store)
}

func testSIPCallWaiting(t *testing.T, store storage.Driver) {
	server, tenant, domain := callbackTestServer(t, store)
	first, firstUser := callbackTestPhone(t, server, store, tenant, domain, "101")
	line, lineUser := callbackTestPhone(t, server, store, tenant, domain, "102")
	second, secondUser := callbackTestPhone(t, server, store, tenant, domain, "103")
	third, thirdUser := callbackTestPhone(t, server, store, tenant, domain, "104")

	dial := func(from *phone) *sip.Request {
		t.Helper()
		return from.authorize(from.start(sip.INVITE, "sip:102@"+server.addr.String(), "", []byte(from.sound())), "SHA-256")
	}
	answer := func(from *phone, invite, incoming *sip.Request) func() {
		t.Helper()
		line.send(reply(incoming, 200, "OK", "<sip:102@"+line.conn.LocalAddr().String()+">", line.sound()))
		line.request(sip.ACK)
		response := from.response(200)
		from.send(from.dialogRequest(sip.ACK, invite, response, true))
		return func() {
			from.send(from.dialogRequest(sip.BYE, invite, response, true))
			from.response(200)
			line.send(reply(line.request(sip.BYE), 200, "OK", "", ""))
		}
	}
	expectBusy := func(from *phone) {
		t.Helper()
		invite := dial(from)
		from.send(from.dialogRequest(sip.ACK, invite, from.response(486), false))
	}
	expectSetting := func(want bool) {
		t.Helper()
		value, err := store.GetSIPExtension(t.Context(), lineUser.ID)
		if err != nil || value.CallWaiting != want {
			t.Fatalf("call waiting = %+v, error %v, want %t", value, err, want)
		}
	}
	toggle := func(code string, enabled bool) {
		t.Helper()
		dialVoiceService(line, code, line.sound())
		expectServiceAudio(t, line, tone(950, 250), false)
		line.send(reply(line.request(sip.BYE), 200, "OK", "", ""))
		waitSIPIdle(t, server, lineUser.ID)
		expectSetting(enabled)
	}

	expectSetting(false)
	invite := dial(first)
	hangupFirst := answer(first, invite, line.request(sip.INVITE))
	expectBusy(second)
	hangupFirst()
	waitSIPIdle(t, server, lineUser.ID)
	waitSIPIdle(t, server, firstUser.ID)
	waitSIPIdle(t, server, secondUser.ID)

	toggle("*70", true)
	invite = dial(first)
	ringing := line.request(sip.INVITE)
	expectBusy(second)
	waitSIPIdle(t, server, secondUser.ID)
	hangupFirst = answer(first, invite, ringing)
	waiting := dial(second)
	other := line.request(sip.INVITE)
	if other.CallID().Value() == ringing.CallID().Value() {
		t.Fatal("second offer reused the first SIP dialog")
	}
	expectBusy(third)
	hangupSecond := answer(second, waiting, other)
	hangupSecond()
	waitSIPIdle(t, server, secondUser.ID)
	waitSIPIdle(t, server, thirdUser.ID)
	assertDirectAudio(t, first, line)
	hangupFirst()
	waitSIPIdle(t, server, lineUser.ID)
	waitSIPIdle(t, server, firstUser.ID)

	toggle("*71", false)
	invite = dial(first)
	hangupFirst = answer(first, invite, line.request(sip.INVITE))
	expectBusy(second)
	hangupFirst()
}
