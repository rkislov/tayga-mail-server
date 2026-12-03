package sipserver

import (
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/config"
)

func TestInboundIVRDialsExtensionOrOperatorAfterLanguageSelection(t *testing.T) {
	st := newVoiceTestStore(t)
	s, tenant, domain := callbackTestServer(t, st)
	carrier := newPhone(t, s, "+74954561234", "", "")
	direct, _ := callbackTestPhone(t, s, st, tenant, domain, "101")
	withZeroPrefix, _ := callbackTestPhone(t, s, st, tenant, domain, "012")
	operator, _ := callbackTestPhone(t, s, st, tenant, domain, "102")
	// The longer number must not be sent to a valid shorter extension.
	callbackTestPhone(t, s, st, tenant, domain, "10")
	did := "+74951239010"
	saved, err := s.PutRouting(t.Context(), tenant.ID, RoutingPlan{
		Trunks: []RoutingTrunk{{SIPTrunkConfig: config.SIPTrunkConfig{
			Name: "test-inbound", Peer: carrier.conn.LocalAddr().String(), MediaPorts: [2]uint16{19540, 19579},
			CallerID: did, Inbound: map[string]string{did: "700"},
		}}},
		Voice: VoiceConfig{
			Menus:  []VoiceMenu{{Extension: "700", Options: map[string]string{"0": "710", "1": "102"}}},
			Queues: []VoiceQueue{{Extension: "710", Agents: []string{"102"}, WaitSeconds: 8}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []struct {
		lang                                       string
		language, extension, operator, unavailable float64
	}{
		{lang: "ru", language: 320, extension: 460, operator: 520, unavailable: 600},
		{lang: "en", language: 340, extension: 780, operator: 840, unavailable: 960},
	} {
		for _, recording := range []struct {
			kind string
			hz   float64
		}{
			{promptLanguageMenu, line.language}, {promptIVRExtension, line.extension},
			{promptIVROperator, line.operator}, {promptIVRInvalid, line.unavailable},
		} {
			state, err := s.PutVoiceNotificationAudio(t.Context(), tenant.ID, saved.Revision, line.lang, recording.kind, wavePCM(tone(recording.hz, 200), 1))
			if err != nil {
				t.Fatal(err)
			}
			saved.Revision = state.Revision
		}
	}
	dial := func(key byte, extensionTone, operatorTone float64) (*sip.Request, *sip.Response) {
		t.Helper()
		body := strings.TrimSpace(carrier.sound()) + " 101\r\na=rtpmap:101 telephone-event/8000\r\n"
		call := carrier.start(sip.INVITE, "sip:"+did+"@"+s.addr.String(), "", []byte(body))
		carrier.send(call)
		answer := carrier.response(200)
		carrier.send(carrier.dialogRequest(sip.ACK, call, answer, true))
		readIVRAudio(t, carrier, 320, 2*time.Second)
		readIVRAudio(t, carrier, 340, 2*time.Second)
		sendIVRDigit(t, carrier, answer, key, 1000)
		readIVRAudio(t, carrier, extensionTone, 2*time.Second)
		readIVRAudio(t, carrier, operatorTone, 2*time.Second)
		return call, answer
	}
	digits := func(answer *sip.Response, sequence string, firstTimestamp uint32) {
		t.Helper()
		for i, char := range []byte(sequence) {
			sendIVRDigit(t, carrier, answer, byte(strings.IndexByte(telephoneDigits, char)), firstTimestamp+uint32(i)*1600)
		}
	}
	expectDestination := func(callee *phone, call *sip.Request, answer *sip.Response) {
		t.Helper()
		invite := callee.request(sip.INVITE)
		if invite.Recipient.User != callee.number {
			t.Fatalf("INVITE reached %q, want %q", invite.Recipient.User, callee.number)
		}
		if callID := invite.CallID(); callID == nil {
			t.Fatal("INVITE was missing a Call-ID")
		}
		callee.send(reply(invite, 200, "OK", "<sip:"+callee.number+"@"+callee.conn.LocalAddr().String()+">", callee.sound()))
		callee.request(sip.ACK)
		bye := carrier.dialogRequest(sip.BYE, call, answer, true)
		bye.CSeq().SeqNo++
		carrier.send(bye)
		carrier.response(200)
		callee.send(reply(callee.request(sip.BYE), 200, "OK", "", ""))
	}

	t.Run("Russian direct extension and invalid number retry", func(t *testing.T) {
		call, answer := dial(1, 460, 520)
		digits(answer, "109#", 3000)
		readIVRAudio(t, carrier, 600, 2*time.Second)
		digits(answer, "101#", 14000)
		expectDestination(direct, call, answer)
	})
	t.Run("English key zero to operator queue", func(t *testing.T) {
		call, answer := dial(2, 780, 840)
		digits(answer, "0", 3000)
		expectDestination(operator, call, answer)
	})
	t.Run("a zero prefixed extension with a pause", func(t *testing.T) {
		call, answer := dial(2, 780, 840)
		digits(answer, "012", 3000)
		expectDestination(withZeroPrefix, call, answer)
	})
}
