package sipserver

import (
	"bytes"
	"slices"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"
	"github.com/zaf/g711"
)

func TestClockWords(t *testing.T) {
	tests := []struct {
		language     string
		hour, minute int
		words        []string
	}{
		{"ru", 0, 0, []string{"intro", "0", "hour_many", "0", "minute_many"}},
		{"ru", 1, 1, []string{"intro", "1", "hour_one", "one_f", "minute_one"}},
		{"ru", 2, 2, []string{"intro", "2", "hour_few", "two_f", "minute_few"}},
		{"ru", 11, 14, []string{"intro", "11", "hour_many", "14", "minute_many"}},
		{"ru", 21, 22, []string{"intro", "20", "1", "hour_one", "20", "two_f", "minute_few"}},
		{"ru", 23, 59, []string{"intro", "20", "3", "hour_few", "50", "9", "minute_many"}},
		{"en", 21, 40, []string{"intro", "20", "1", "hour_many", "and", "40", "minute_many"}},
		{"en", 1, 1, []string{"intro", "1", "hour_one", "and", "1", "minute_one"}},
	}
	for _, test := range tests {
		now := time.Date(2026, 12, 2, test.hour, test.minute, 0, 0, time.UTC)
		if got := clockWords(test.language, now); !slices.Equal(got, test.words) {
			t.Errorf("%s %02d:%02d: got %v, want %v", test.language, test.hour, test.minute, got, test.words)
		}
	}
}

func TestClockRecordingsCoverEveryMinute(t *testing.T) {
	packs, err := clockPacks()
	if err != nil {
		t.Fatal(err)
	}
	for _, language := range notificationLanguages {
		for _, voice := range notificationVoices {
			t.Run(language+"/"+voice, func(t *testing.T) {
				clips := packs[language+"/"+voice]
				for minute := 0; minute < 24*60; minute++ {
					now := time.Date(2026, 12, 2, 0, minute, 0, 0, time.UTC)
					for _, word := range clockWords(language, now) {
						clip := clips[word]
						if len(clip) < 800 || bytes.Count(clip, []byte{0}) == len(clip) {
							t.Fatalf("missing or silent recording %s", word)
						}
					}
				}
			})
		}
		if bytes.Equal(packs[language+"/female"]["intro"], packs[language+"/male"]["intro"]) {
			t.Fatalf("%s voice introductions are identical", language)
		}
	}
}

func TestTimeServiceCallUsesUpdatedCodeAndVoice(t *testing.T) {
	store := newVoiceTestStore(t)
	server, tenant, domain := callbackTestServer(t, store)
	caller, _ := callbackTestPhone(t, server, store, tenant, domain, "101")
	ctx := t.Context()
	view, err := server.GetServiceCodes(ctx, tenant.ID)
	if err != nil || view.Time.Code != defaultTimeServiceCode || !view.Time.Enabled {
		t.Fatalf("default time service: %+v, %v", view, err)
	}
	settings := TimeServiceSettings{Enabled: true, Code: "*753", TimeZone: "Asia/Yekaterinburg"}
	view, err = server.PutServiceCodes(ctx, tenant.ID, view.Revision, settings)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.PutVoiceNotificationProfile(ctx, tenant.ID, view.Revision, "en", "male"); err != nil {
		t.Fatal(err)
	}

	dial := func(code string) *sip.Request {
		req := caller.start(sip.INVITE, "sip:"+code+"@"+server.addr.String(), "", []byte(caller.sound()))
		return caller.authorize(req, "SHA-256")
	}
	stale := dial(defaultTimeServiceCode)
	rejected := caller.response(404)
	caller.send(caller.dialogRequest(sip.ACK, stale, rejected, false))

	clock, err := compileTimeService(&settings)
	if err != nil {
		t.Fatal(err)
	}
	before := time.Now().In(clock.location)
	call := dial(settings.Code)
	answer := caller.response(200)
	after := time.Now().In(clock.location)
	caller.send(caller.dialogRequest(sip.ACK, call, answer, true))

	var expected [][]byte
	for _, now := range []time.Time{before, after} {
		audio, err := clockAnnouncement("en", "male", now)
		if err != nil {
			t.Fatal(err)
		}
		expected = append(expected, g711.EncodeUlaw(audio))
	}
	var played []byte
	if err := caller.rtp.SetReadDeadline(time.Now().Add(12 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for len(played) < max(len(expected[0]), len(expected[1])) {
		var buffer [2048]byte
		n, _, err := caller.rtp.ReadFromUDP(buffer[:])
		if err != nil {
			t.Fatal(err)
		}
		var packet rtp.Packet
		if err := packet.Unmarshal(buffer[:n]); err != nil {
			t.Fatal(err)
		}
		played = append(played, packet.Payload...)
		if bytes.Equal(played, expected[0]) || bytes.Equal(played, expected[1]) {
			break
		}
	}
	if !bytes.Equal(played, expected[0]) && !bytes.Equal(played, expected[1]) {
		t.Fatal("RTP did not contain the current time in the selected voice and time zone")
	}
	bye := caller.request(sip.BYE)
	caller.send(sip.NewResponseFromRequest(bye, 200, "OK", nil))
}
