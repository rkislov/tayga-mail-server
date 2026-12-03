package sipserver

import (
	"bytes"
	"slices"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"
	"github.com/tayga/tms/internal/storage"
	"github.com/zaf/g711"
)

func dialVoiceService(caller *phone, code, body string) (*sip.Request, *sip.Response) {
	req := caller.authorize(caller.start(sip.INVITE, "sip:"+code+"@"+caller.server.String(), "", []byte(body)), "SHA-256")
	answer := caller.response(200)
	caller.send(caller.dialogRequest(sip.ACK, req, answer, true))
	return req, answer
}

func readDialServiceRTP(t *testing.T, caller *phone, deadline time.Time) rtp.Packet {
	t.Helper()
	if err := caller.rtp.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	var wire [2048]byte
	n, _, err := caller.rtp.ReadFromUDP(wire[:])
	if err != nil {
		t.Fatal(err)
	}
	var packet rtp.Packet
	if err := packet.Unmarshal(wire[:n]); err != nil {
		t.Fatal(err)
	}
	return packet
}

func expectServiceAudio(t *testing.T, caller *phone, pcm []byte, discardPrevious bool) {
	t.Helper()
	expected := g711.EncodeUlaw(pcm)
	var played []byte
	deadline := time.Now().Add(time.Duration(len(expected))*time.Second/8000 + 2*time.Second)
	for len(played) < len(expected) || discardPrevious {
		packet := readDialServiceRTP(t, caller, deadline)
		played = append(played, packet.Payload...)
		if discardPrevious && bytes.Contains(played, expected) {
			return
		}
	}
	if !bytes.Equal(played, expected) {
		t.Fatal("received a different voice announcement")
	}
}

func TestSIPDialServiceEchoAndExtension(t *testing.T) {
	store := newVoiceTestStore(t)
	s, tenant, domain := callbackTestServer(t, store)
	caller, _ := callbackTestPhone(t, s, store, tenant, domain, "101")
	t.Run("echo", func(t *testing.T) {
		caller, _ := callbackTestPhone(t, s, store, tenant, domain, "102")
		req, answer := dialVoiceService(caller, "*43", caller.sound())
		payload := g711.EncodeUlaw(tone(523, 20))
		packet := &rtp.Packet{Header: rtp.Header{Version: 2, SSRC: 17, Timestamp: 4000, SequenceNumber: 1}, Payload: payload}
		wire, err := packet.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := caller.rtp.WriteToUDP(wire, advertisedAudio(t, answer.Body())); err != nil {
			t.Fatal(err)
		}
		echo := readDialServiceRTP(t, caller, time.Now().Add(2*time.Second))
		if !bytes.Equal(echo.Payload, payload) || echo.SSRC == packet.SSRC || echo.Timestamp != packet.Timestamp {
			t.Fatal("the test did not echo the original audio under a server SSRC")
		}
		bye := caller.dialogRequest(sip.BYE, req, answer, true)
		bye.CSeq().SeqNo++
		caller.send(bye)
		caller.response(200)
	})
	t.Run("extension", func(t *testing.T) {
		_, _ = dialVoiceService(caller, "*65", caller.sound())
		pcm, err := clockAnnouncement("ru", "female", []string{"my_extension_intro", "1", "0", "1"})
		if err != nil {
			t.Fatal(err)
		}
		expectServiceAudio(t, caller, pcm, false)
		bye := caller.request(sip.BYE)
		caller.send(sip.NewResponseFromRequest(bye, 200, "OK", nil))
	})
}

func TestSIPDialServiceVoicemailPlaysOnlyOwnMessages(t *testing.T) {
	store := newVoiceTestStore(t)
	s, tenant, domain := callbackTestServer(t, store)
	caller, user := callbackTestPhone(t, s, store, tenant, domain, "101")
	_, outsider := callbackTestPhone(t, s, store, tenant, domain, "102")
	ctx := t.Context()
	save := func(user *storage.User, order int64, pcm []byte) {
		t.Helper()
		err := store.SaveSIPMedia(ctx, storage.SIPMedia{
			ID: storage.NewID(), UserID: user.ID, TenantID: user.TenantID, Kind: "voicemail",
			CreatedAt: order, Seconds: len(pcm) / 16000,
		}, wavePCM(pcm, 1))
		if err != nil {
			t.Fatal(err)
		}
	}
	older, long := tone(350, 240), tone(530, 31000)
	save(user, 1, older)
	save(user, 2, long)
	// Newer audio in another mailbox within the same tenant must not be heard.
	save(outsider, 3, tone(750, 250))

	invite, answer := dialVoiceService(caller, "*97", caller.sound())
	intro, err := clockAnnouncement("ru", "female", []string{"mail_message"})
	if err != nil {
		t.Fatal(err)
	}
	expectServiceAudio(t, caller, slices.Concat(intro, long[:640]), true)
	callbackDTMF(t, caller, invite, answer, "1")
	expectServiceAudio(t, caller, slices.Concat(intro, older), true)

	info := caller.dialogRequest(sip.INFO, invite, answer, true)
	info.CSeq().SeqNo += 2
	info.AppendHeader(sip.NewHeader("Content-Type", "application/dtmf-relay"))
	info.SetBody([]byte("Signal=0\r\nDuration=160\r\n"))
	caller.send(info)
	caller.response(200)
	bye := caller.request(sip.BYE)
	caller.send(sip.NewResponseFromRequest(bye, 200, "OK", nil))

	// Another extension with no messages hears the empty inbox announcement.
	empty, _ := callbackTestPhone(t, s, store, tenant, domain, "103")
	dialVoiceService(empty, "*97", empty.sound())
	emptyAudio, err := clockAnnouncement("ru", "female", []string{"mail_empty"})
	if err != nil {
		t.Fatal(err)
	}
	expectServiceAudio(t, empty, emptyAudio, false)
	bye = empty.request(sip.BYE)
	empty.send(sip.NewResponseFromRequest(bye, 200, "OK", nil))
}

func TestBuiltinSIPServiceVoiceClips(t *testing.T) {
	for _, language := range notificationLanguages {
		for _, voice := range notificationVoices {
			for _, name := range []string{"my_extension_intro", "mail_empty", "mail_message", "mail_controls", "mail_end", "mail_unavailable"} {
				audio, err := clockAnnouncement(language, voice, []string{name})
				if err != nil || len(audio) < 800 {
					t.Errorf("%s/%s/%s: %d bytes, %v", language, voice, name, len(audio), err)
				}
			}
		}
	}
}
