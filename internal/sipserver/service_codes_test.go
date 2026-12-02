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

func TestClockTimeWords(t *testing.T) {
	tests := []struct {
		language             string
		hour, minute, second int
		words                []string
	}{
		{"ru", 0, 0, 0, []string{"intro", "0", "hour_many", "0", "minute_many", "0", "second_many"}},
		{"ru", 1, 1, 1, []string{"intro", "1", "hour_one", "one_f", "minute_one", "one_f", "second_one"}},
		{"ru", 2, 2, 2, []string{"intro", "2", "hour_few", "two_f", "minute_few", "two_f", "second_few"}},
		{"ru", 11, 14, 11, []string{"intro", "11", "hour_many", "14", "minute_many", "11", "second_many"}},
		{"ru", 21, 22, 24, []string{"intro", "20", "1", "hour_one", "20", "two_f", "minute_few", "20", "4", "second_few"}},
		{"ru", 23, 59, 59, []string{"intro", "20", "3", "hour_few", "50", "9", "minute_many", "50", "9", "second_many"}},
		{"en", 21, 40, 4, []string{"intro", "20", "1", "hour_many", "40", "minute_many", "and", "4", "second_many"}},
		{"en", 1, 1, 1, []string{"intro", "1", "hour_one", "1", "minute_one", "and", "1", "second_one"}},
	}
	for _, test := range tests {
		now := time.Date(2026, 12, 2, test.hour, test.minute, test.second, 0, time.UTC)
		if got := clockTimeWords(test.language, now); !slices.Equal(got, test.words) {
			t.Errorf("%s %s: got %v, want %v", test.language, now.Format(time.TimeOnly), got, test.words)
		}
	}
}

func TestClockDateWords(t *testing.T) {
	moscow, err := time.LoadLocation("Europe/Moscow")
	if err != nil {
		t.Fatal(err)
	}
	afterMidnight := time.Date(2026, 12, 1, 21, 0, 2, 0, time.UTC).In(moscow)
	tests := []struct {
		language string
		now      time.Time
		words    []string
	}{
		{"ru", afterMidnight, []string{"weekday_3", "day_2", "month_12", "two_f", "thousand_few", "20", "year_6", "year_end"}},
		{"en", afterMidnight, []string{"weekday_3", "month_12", "day_2", "2", "thousand", "20", "6"}},
		{"ru", time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC), []string{"weekday_4", "day_29", "month_2", "two_f", "thousand_few", "20", "year_4", "year_end"}},
		{"ru", time.Date(1999, 12, 31, 0, 0, 0, 0, time.UTC), []string{"weekday_5", "day_31", "month_12", "thousand_one", "900", "90", "year_9", "year_end"}},
		{"ru", time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), []string{"weekday_6", "day_1", "month_1", "year_2000", "year_end"}},
		{"ru", time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC), []string{"weekday_5", "day_1", "month_1", "two_f", "thousand_few", "year_100", "year_end"}},
		{"en", time.Date(1999, 12, 31, 0, 0, 0, 0, time.UTC), []string{"weekday_5", "month_12", "day_31", "1", "thousand", "9", "hundred", "90", "9"}},
	}
	for _, test := range tests {
		if got := clockDateWords(test.language, test.now); !slices.Equal(got, test.words) {
			t.Errorf("%s %s: got %v, want %v", test.language, test.now.Format(time.DateOnly), got, test.words)
		}
	}
	if got := clockTimeWords("ru", afterMidnight); got[len(got)-2] != "two_f" || got[len(got)-1] != "second_few" {
		t.Errorf("time after midnight lost the seconds: %v", got)
	}
}

func TestClockRecordingsCoverCalendarAndTime(t *testing.T) {
	packs, err := clockPacks()
	if err != nil {
		t.Fatal(err)
	}
	for _, language := range notificationLanguages {
		required := make(map[string]bool)
		for second := 0; second < 24*60*60; second++ {
			now := time.Date(2026, 12, 2, 0, 0, second, 0, time.UTC)
			for _, word := range clockTimeWords(language, now) {
				required[word] = true
			}
		}
		for day := 1; day <= 366; day++ {
			now := time.Date(2024, 1, day, 0, 0, 0, 0, time.UTC)
			for _, word := range clockDateWords(language, now) {
				required[word] = true
			}
		}
		for year := 1; year <= 9999; year++ {
			now := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
			for _, word := range clockDateWords(language, now) {
				required[word] = true
			}
		}
		for _, voice := range notificationVoices {
			t.Run(language+"/"+voice, func(t *testing.T) {
				clips := packs[language+"/"+voice]
				for word := range required {
					clip := clips[word]
					if len(clip) < 800 || bytes.Count(clip, []byte{0}) == len(clip) {
						t.Errorf("missing or silent recording %s", word)
					}
				}
			})
		}
		if bytes.Equal(packs[language+"/female"]["weekday_3"], packs[language+"/male"]["weekday_3"]) {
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

	local := time.FixedZone("Yekaterinburg", 5*60*60)
	before := time.Now().In(local).Truncate(time.Second)
	call := dial(settings.Code)
	answer := caller.response(200)
	after := time.Now().In(local).Truncate(time.Second)
	caller.send(caller.dialogRequest(sip.ACK, call, answer, true))

	var expected [][]byte
	var longest int
	for now := before; !now.After(after); now = now.Add(time.Second) {
		audio, err := clockAnnouncement("en", "male", now)
		if err != nil {
			t.Fatal(err)
		}
		expected = append(expected, g711.EncodeUlaw(audio))
		longest = max(longest, len(audio)/2)
	}
	var played []byte
	if err := caller.rtp.SetReadDeadline(time.Now().Add(time.Duration(longest)*time.Second/8000 + 4*time.Second)); err != nil {
		t.Fatal(err)
	}
	matches := func() bool {
		return slices.ContainsFunc(expected, func(want []byte) bool { return bytes.Equal(played, want) })
	}
	for len(played) < longest {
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
		if matches() {
			break
		}
	}
	if !matches() {
		t.Fatal("RTP did not contain the local date, weekday, and time to the second in the selected voice")
	}
	bye := caller.request(sip.BYE)
	caller.send(sip.NewResponseFromRequest(bye, 200, "OK", nil))
}
