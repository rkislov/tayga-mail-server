package sipserver

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/zaf/g711"
)

func TestInboundIVRKeepsLanguageThroughQueueAndVoicemail(t *testing.T) {
	st := newVoiceTestStore(t)
	s, tenant, domain := callbackTestServer(t, st)
	ctx := t.Context()
	carrier := newPhone(t, s, "+74954561234", "", "")
	did := "+74951239000"
	directDID := "+74951239001"
	languageSelection := false
	mailbox, err := st.CreateUser(ctx, &storage.User{
		TenantID: tenant.ID, DomainID: domain.ID, Email: "103@" + domain.Name, LocalPart: "103", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Provision(ctx, st, mailbox, "103"); err != nil {
		t.Fatal(err)
	}

	media := []struct {
		lang                                   string
		digit                                  byte
		choice, menu, wait, timeout, voicemail float64
	}{
		{lang: "ru", digit: 1, choice: 310, menu: 470, wait: 680, timeout: 730, voicemail: 760},
		{lang: "en", digit: 2, choice: 330, menu: 580, wait: 830, timeout: 910, voicemail: 980},
	}
	greetings := map[string][]byte{}
	for _, item := range media {
		greetings[item.lang] = wavePCM(tone(item.menu, 950), 1)
	}
	saved, err := s.PutRouting(ctx, tenant.ID, RoutingPlan{
		Trunks: []RoutingTrunk{{SIPTrunkConfig: config.SIPTrunkConfig{
			Name: "test-operator", Peer: carrier.conn.LocalAddr().String(), MediaPorts: [2]uint16{19500, 19539},
			CallerID: did, Inbound: map[string]string{did: "700", directDID: "701"},
		}}},
		Voice: VoiceConfig{Voicemail: true,
			Menus: []VoiceMenu{
				{Extension: "700", Prompts: greetings, DirectDial: &languageSelection, Options: map[string]string{"1": "710", "2": "710"}},
				{Extension: "701", Prompts: greetings, DirectDial: &languageSelection, Options: map[string]string{"1": "710"}, LanguageSelection: &languageSelection},
			},
			Queues: []VoiceQueue{{Extension: "710", Agents: []string{"102"}, WaitSeconds: 5, TimeoutTo: "103"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	revision := saved.Revision
	for _, item := range media {
		for _, prompt := range []struct {
			kind string
			hz   float64
			ms   int
		}{
			{promptLanguageMenu, item.choice, 240},
			{promptQueueWait, item.wait, 200},
			{promptQueueTimeout, item.timeout, 250},
			{promptVoicemail, item.voicemail, 500},
		} {
			state, err := s.PutVoiceNotificationAudio(ctx, tenant.ID, revision, item.lang, prompt.kind, wavePCM(tone(prompt.hz, prompt.ms), 1))
			if err != nil {
				t.Fatal(err)
			}
			revision = state.Revision
		}
	}
	for _, item := range media {
		t.Run(item.lang, func(t *testing.T) {
			body := strings.TrimSpace(carrier.sound()) + " 101\r\na=rtpmap:101 telephone-event/8000\r\n"
			call := carrier.start(sip.INVITE, "sip:"+did+"@"+s.addr.String(), "", []byte(body))
			carrier.send(call)
			answer := carrier.response(200)
			carrier.send(carrier.dialogRequest(sip.ACK, call, answer, true))
			readIVRAudio(t, carrier, media[0].choice, 2*time.Second)
			readIVRAudio(t, carrier, media[1].choice, 2*time.Second)
			if item.digit == 1 {
				sendIVRDigit(t, carrier, answer, item.digit, 2000)
			} else {
				callbackDTMF(t, carrier, call, answer, "2")
			}
			readIVRAudio(t, carrier, item.menu, 2*time.Second)
			if item.digit == 1 {
				// Repeat the end of the language key with the same RTP timestamp.
				// It must stay in the language phase even when the main IVR uses "1".
				sendIVRDigit(t, carrier, answer, 1, 2000)
				readIVRAudio(t, carrier, item.menu, time.Second)
			}
			sendIVRDigit(t, carrier, answer, item.digit, 5000)
			readIVRAudio(t, carrier, item.wait, 2*time.Second)
			readIVRAudio(t, carrier, item.timeout, 7*time.Second)
			readIVRAudio(t, carrier, item.voicemail, 2*time.Second)
			readIVRAudio(t, carrier, 950, 2*time.Second)
			time.Sleep(340 * time.Millisecond)
			sendVoiceRTP(t, carrier.rtp, advertisedAudio(t, answer.Body()))
			time.Sleep(50 * time.Millisecond)
			bye := carrier.dialogRequest(sip.BYE, call, answer, true)
			bye.CSeq().SeqNo += 2
			carrier.send(bye)
			carrier.response(200)
			waitMedia(t, st, tenant.ID, mailbox.ID, "voicemail")
		})
	}
	t.Run("language selection disabled", func(t *testing.T) {
		call := carrier.start(sip.INVITE, "sip:"+directDID+"@"+s.addr.String(), "", []byte(carrier.sound()))
		carrier.send(call)
		answer := carrier.response(200)
		carrier.send(carrier.dialogRequest(sip.ACK, call, answer, true))
		readIVRAudio(t, carrier, media[0].menu, 2*time.Second)
		bye := carrier.dialogRequest(sip.BYE, call, answer, true)
		bye.CSeq().SeqNo++
		carrier.send(bye)
		carrier.response(200)
	})
}

func readIVRAudio(t *testing.T, carrier *phone, hz float64, timeout time.Duration) {
	t.Helper()
	match := g711.EncodeUlaw(tone(hz, 20))
	if err := carrier.rtp.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		t.Fatal(err)
	}
	for {
		var buf [2048]byte
		n, _, err := carrier.rtp.ReadFromUDP(buf[:])
		if err != nil {
			t.Fatalf("waiting for %g Hz marker: %v", hz, err)
		}
		var pkt rtp.Packet
		if pkt.Unmarshal(buf[:n]) == nil && bytes.Equal(pkt.Payload, match) {
			return
		}
	}
}

func sendIVRDigit(t *testing.T, carrier *phone, answer *sip.Response, digit byte, timestamp uint32) {
	t.Helper()
	pkt := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 101, SSRC: 17, Timestamp: timestamp},
		Payload: []byte{digit, 0x80, 0, 160}}
	wire, err := pkt.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := carrier.rtp.WriteToUDP(wire, advertisedAudio(t, answer.Body())); err != nil {
		t.Fatal(err)
	}
}

func TestIVRLocalizedCallbackAndPreviousRecording(t *testing.T) {
	legacy := tone(410, 120)
	english := tone(620, 150)
	setup := VoiceConfig{
		Menus: []VoiceMenu{{Extension: "700", Prompt: wavePCM(legacy, 1), PromptLanguage: "ru", Options: map[string]string{"1": "710"}}},
		Queues: []VoiceQueue{{Extension: "710", Agents: []string{"102"}, WaitSeconds: 10,
			Callback: &QueueCallbackConfig{Digit: "#", Prompts: map[string][]byte{"en": wavePCM(english, 1)}},
		}},
	}
	voice, err := compileVoice(setup, &voiceNotifications{Language: "en", Voice: "male"})
	if err != nil {
		t.Fatal(err)
	}
	ivr := voice.menus["700"]
	if !bytes.Equal(ivr.pcm["ru"], legacy) || !bytes.Equal(ivr.pcm["en"], voice.announcement("en", promptIVR)) {
		t.Fatal("original greeting escaped the language it was assigned")
	}
	russianCallback, err := builtinCallbackPrompt("ru", "male", strings.Index(telephoneDigits, "#"))
	if err != nil {
		t.Fatal(err)
	}
	one, err := builtinCallbackPrompt("ru", "male", 1)
	if err != nil {
		t.Fatal(err)
	}
	callback := voice.queues["710"].callbackPCM
	if !bytes.Equal(callback["ru"], russianCallback) || bytes.Equal(callback["ru"], one) || !bytes.Equal(callback["en"], english) {
		t.Fatal("callback announcement did not use the correct language and key")
	}
}
