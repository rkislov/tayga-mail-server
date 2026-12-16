// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	codec "github.com/pion/opus"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/meetingmedia"
)

func TestCaptionFloor(t *testing.T) {
	if _, err := newCaptionPool(Options{CaptionSource: "xx", CaptionEngine: "test"}); err == nil {
		t.Fatal("incomplete engine configuration")
	}
	if languageBit("ru") != 1 || languageBit("en") != 2 || languageBit("zh") != 4 || languageBit("ar") != 8 || languageBit("../en") != 0 {
		t.Fatal("language mask")
	}
	h := (&captionPool{}).room(t.Context(), false, 0)
	run := &captionRun{frames: make(chan captionFrame, 1)}
	h.running.Store(run)
	private, public := &peer{}, &peer{}
	private.channels.Store(&meetingmedia.AudioChannels{Send: 2, Listen: 2})
	private.voice.energy, public.voice.energy = 100, 100
	private.voice.frame = &voiceFrame{321}
	public.voice.frame = &voiceFrame{456}
	stages := []*peer{private, public}
	h.capture(time.Now(), stages)
	h.capture(time.Now(), stages)
	if (<-run.frames).pcm[0] != 456 {
		t.Fatal("leaked private channel")
	}
	public.voice.configured = true
	public.voice.channels.Send = 2
	h.capture(time.Now(), stages)
	if (<-run.frames).pcm[0] != 0 {
		t.Fatal("previous frame from a private channel crossed a reassignment")
	}
	public.voice.channels.Send = 1
	public.captionsClosed.Store(true)
	h.capture(time.Now(), stages)
	if (<-run.frames).pcm[0] != 0 {
		t.Fatal("leaked detached speaker")
	}
}

func TestCaptionLanguages(t *testing.T) {
	base := os.Getenv("TAYGA_TEST_CAPTIONS")
	if base == "" {
		t.Skip("requires local test caption adapter and speech fixtures")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	n, err := Start(ctx, Options{Listen: "127.0.0.1:0", Token: strings.Repeat("x", 32), Capacity: 8, CaptionEngine: base, CaptionSource: "ru", CaptionModel: os.Getenv("TAYGA_TEST_SPEECH_MODEL"), CaptionTranslations: os.Getenv("TAYGA_TEST_TRANSLATIONS"), CaptionRooms: 1})
	must(err)
	defer n.Close()
	srv := httptest.NewTLSServer(n)
	defer srv.Close()
	client := meetingmedia.Client{Origin: srv.URL, HTTP: srv.Client(), Token: n.token}
	room := uuid.NewString()
	type incoming struct {
		who   int
		event captionEvent
		at    time.Time
	}
	events := make(chan incoming, 512)
	var channels [5]*webrtc.DataChannel
	var mic *webrtc.TrackLocalStaticRTP
	var ids [5]string
	for i := range channels {
		ids[i] = uuid.NewString()
		tracks, _ := connectMeetingLayout(t, ctx, n, room, ids[i], meetingmedia.Offer{Slot: i, StageSize: 5}, func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
			for {
				if _, _, err := tr.ReadRTP(); err != nil {
					return
				}
			}
		}, func(pc *webrtc.PeerConnection) {
			dc, e := pc.CreateDataChannel(captionLabel, nil)
			must(e)
			channels[i] = dc
			dc.OnMessage(func(m webrtc.DataChannelMessage) {
				var msg captionEvent
				if json.Unmarshal(m.Data, &msg) == nil {
					select {
					case events <- incoming{i, msg, time.Now()}:
					case <-ctx.Done():
					}
				}
			})
		})
		if i == 0 {
			mic = tracks[0]
		}
	}
	wait := func(count int, state string, only int) {
		t.Helper()
		seen := map[int]bool{}
		for len(seen) < count {
			select {
			case ev := <-events:
				if ev.event.State == "error" {
					t.Fatal("engine error")
				}
				if ev.event.State == state && (only < 0 || ev.who == only) {
					seen[ev.who] = true
				}
			case <-ctx.Done():
				t.Fatal("missing", state, seen)
			}
		}
	}
	wait(5, "off", -1)
	if len(n.captions.slots) != 0 {
		t.Fatal("speech started without an opt-in")
	}
	_, err = client.WithAudio(&meetingmedia.AudioChannels{Send: 2, Listen: 2}).Refresh(ctx, room, ids[4], nil)
	must(err)
	must(channels[4].SendText("ru"))
	wait(1, "denied", 4)
	started := time.Now()
	for i, lang := range captionLanguages {
		must(channels[i].SendText(lang))
	}
	wait(4, "ready", -1)
	t.Logf("4 listeners, 1 shared room worker ready in %s, isolated listener denied", time.Since(started).Round(time.Millisecond))
	pcm, err := os.ReadFile(filepath.Join(os.Getenv("TAYGA_TEST_SPEECH_FIXTURES"), "goal.pcm"))
	must(err)
	if len(pcm) == 0 {
		t.Fatal("empty fixture")
	}
	enc, err := codec.NewEncoder(codec.WithSampleRate(48000), codec.WithChannels(1), codec.WithBitrate(32000), codec.WithApplication(codec.ApplicationVoIP))
	must(err)
	// Optional local integration with the desktop test. Only use synthetic fixtures.
	var render *json.Encoder
	if path := os.Getenv("TAYGA_TEST_CAPTION_PIPE"); path != "" {
		stat, e := os.Stat(path)
		must(e)
		if stat.Mode()&os.ModeNamedPipe == 0 {
			t.Fatal("expected a local FIFO")
		}
		f, e := os.OpenFile(path, os.O_WRONLY, 0)
		must(e)
		defer f.Close()
		render = json.NewEncoder(f)
	}
	var first [4]time.Duration
	var final [4]string
	pcm = append(pcm, make([]byte, 48000*2*5)...)
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	start := time.Now()
	seq := 0
	for seq < len(pcm)/1920 {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case ev := <-events:
			msg := ev.event
			if msg.State == "error" {
				t.Fatal("caption engine unavailable")
			}
			if msg.Text == "" {
				continue
			}
			if ev.who >= 4 || msg.Language != captionLanguages[ev.who] {
				t.Fatal("crossed languages or channels", ev.who, msg.Language)
			}
			if render != nil {
				must(render.Encode(struct {
					Start int64
					Line  captionEvent
				}{start.UnixNano(), msg}))
			}
			if first[ev.who] == 0 {
				first[ev.who] = ev.at.Sub(start)
			}
			if msg.Final {
				final[ev.who] = msg.Text
			}
		case <-tick.C:
			var buf [1275]byte
			size, e := enc.Encode(pcm[seq*1920:(seq+1)*1920], buf[:])
			must(e)
			seq++
			must(mic.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: uint16(seq), Timestamp: uint32(seq) * voiceSamples}, Payload: buf[:size]}))
		}
	}
	for i, txt := range final {
		t.Logf("%s first %s, final: %s", captionLanguages[i], first[i].Round(time.Millisecond), txt)
		if txt == "" || first[i] <= 0 || first[i] > 3*time.Second {
			t.Errorf("missing or delayed %s", captionLanguages[i])
		}
	}
	if !strings.Contains(final[0], "звук") || !strings.Contains(strings.ToLower(final[1]), "sound") || !strings.ContainsAny(final[2], "质音声") || !strings.ContainsAny(final[3], "صوت") {
		t.Fatal("speech fixture not preserved across languages")
	}
	_, err = client.WithAudio(&meetingmedia.AudioChannels{Send: 1, Listen: 2}).Refresh(ctx, room, ids[0], nil)
	must(err)
	wait(1, "denied", 0)
	must(channels[1].SendText("zh"))
	wait(1, "ready", 1)
	for _, dc := range channels[1:4] {
		must(dc.SendText("off"))
	}
	wait(3, "off", -1)
	for len(n.captions.slots) > 0 && ctx.Err() == nil {
		time.Sleep(10 * time.Millisecond)
	}
	if len(n.captions.slots) != 0 {
		t.Fatal("room worker leaked")
	}
	t.Log("permission revoked, personal selection switched, last listener off released engine")
}
