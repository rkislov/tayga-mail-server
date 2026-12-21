// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"encoding/json"
	"flag"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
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
	run := &captionRun{frames: make(chan captionFrame, 1), cancel: func() {}}
	h.running.Store(run)
	private, public := &peer{}, &peer{}
	private.channels.Store(&meetingmedia.AudioChannels{Send: 2, Listen: 2})
	private.voice.energy, public.voice.energy = 100, 100
	private.voice.frame = &voiceFrame{321}
	public.voice.frame = &voiceFrame{456}
	stages := []*peer{private, public}
	h.capture(time.Now(), stages)
	h.capture(time.Now(), stages)
	if (<-run.frames).tracks[0].pcm[0] != 456 {
		t.Fatal("leaked private channel")
	}
	public.voice.configured = true
	public.voice.channels.Send = 2
	h.capture(time.Now(), stages)
	if len((<-run.frames).tracks) != 0 {
		t.Fatal("previous frame from a private channel crossed a reassignment")
	}
	public.voice.channels.Send = 1
	public.captionsClosed.Store(true)
	h.capture(time.Now(), stages)
	if len((<-run.frames).tracks) != 0 {
		t.Fatal("leaked detached speaker")
	}
}

func TestCaptionReserve(t *testing.T) {
	for _, warm := range []int{-1, 3, 9} {
		if _, err := newCaptionPool(Options{CaptionRooms: 2, CaptionWarm: warm}); err == nil {
			t.Fatal("invalid caption reserve", warm)
		}
	}
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX shell")
	}
	dir := t.TempDir()
	tool := filepath.Join(dir, "worker")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\necho ready\nwhile read -r line;do echo ok;done\n"), 0700); err != nil {
		t.Fatal(err)
	}
	p := &captionPool{engine: tool, translations: dir, model: dir, source: "ru",
		slots: make(chan struct{}, 2), cold: make(chan struct{}, 1), warm: make(chan *captionWorker)}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	p.start(ctx)
	defer func() { cancel(); p.preload.Wait() }()
	waitIdle := func() {
		t.Helper()
		for p.idle.Load() != 1 && ctx.Err() == nil {
			time.Sleep(time.Millisecond)
		}
		if ctx.Err() != nil {
			t.Fatal("no standby worker")
		}
	}
	waitIdle()
	first, closeFirst := p.acquire(ctx)
	if first == nil || len(p.cold) != 0 {
		t.Fatal("warm worker not preferred")
	}
	second, closeSecond := p.acquire(ctx)
	if second == nil || second == first || len(p.cold) != 1 {
		t.Fatal("wrong cold worker accounting")
	}
	defer closeSecond()
	full, stop := context.WithTimeout(ctx, 10*time.Millisecond)
	defer stop()
	if extra, closeExtra := p.acquire(full); extra != nil {
		closeExtra()
		t.Fatal("exceeded room limit")
	}
	closeFirst()
	waitIdle()
	next, closeNext := p.acquire(ctx)
	if next == nil || next == first {
		t.Fatal("reused a previous room's recognizer")
	}
	defer closeNext()
	if _, err := next.stdin.Write([]byte("frame\n")); err != nil || !next.scan.Scan() || next.scan.Text() != "ok" {
		t.Fatal("replacement unavailable")
	}
	cancel()
	select {
	case <-next.done:
	case <-time.After(2 * time.Second):
		t.Fatal("worker survived node shutdown")
	}
}

type captionCheck struct {
	name  string
	words [4]string
}

// The clips and expected words are specific to fixtures-macos.sh.
var captionChecks = [...]captionCheck{
	{"goal", [4]string{"звук", "sound", "音", "صوت"}},
	{"topic", [4]string{"проект", "project", "项目", "مشروع"}},
	{"question", [4]string{"отч", "report", "报告", "تقرير"}},
	{"decision", [4]string{"пятниц", "friday", "周五", "جمعة"}},
}

func TestCaptionLanguages(t *testing.T) {
	base := os.Getenv("TAYGA_TEST_CAPTIONS")
	if base == "" {
		t.Skip("requires local test caption adapter and speech fixtures")
	}
	rooms, rotation := 1, 0
	if os.Getenv("TAYGA_TEST_CAPTION_LOAD") == "1" {
		rooms = len(captionChecks)
		parallel, _ := strconv.Atoi(flag.Lookup("test.parallel").Value.String())
		if parallel < rooms {
			t.Fatal("synchronized caption test requires -parallel=4")
		}
		if value := os.Getenv("TAYGA_TEST_CAPTION_PRIMARY"); value != "" {
			rotation = -1
			for i, check := range captionChecks {
				if check.name == value {
					rotation = i
				}
			}
			if rotation < 0 {
				t.Fatal("unknown primary fixture")
			}
		}
	}
	timeout := time.Minute
	if os.Getenv("TAYGA_TEST_LIVE_SUMMARY") != "" {
		timeout = 7 * time.Minute
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	warm := 0
	if os.Getenv("TAYGA_TEST_CAPTION_WARM") == "1" {
		warm = rooms
	}
	startup := time.Now()
	n, err := Start(ctx, Options{
		Listen: "127.0.0.1:0", Token: strings.Repeat("x", 32), Capacity: rooms * 5,
		SummaryModel: os.Getenv("TAYGA_TEST_LIVE_SUMMARY"), CaptionEngine: base, CaptionSource: "ru", CaptionModel: os.Getenv("TAYGA_TEST_SPEECH_MODEL"),
		CaptionTranslations: os.Getenv("TAYGA_TEST_TRANSLATIONS"), CaptionRooms: rooms, CaptionWarm: warm,
	})
	must(err)
	defer n.Close()
	if warm > 0 {
		for n.captions.idle.Load() != int32(warm) && time.Since(startup) < 25*time.Second {
			time.Sleep(10 * time.Millisecond)
		}
		if n.captions.idle.Load() != int32(warm) || len(n.captions.slots) != 0 {
			t.Fatal("warm workers not available")
		}
		t.Logf("%d fresh standby workers loaded in %s, zero active rooms", warm, time.Since(startup).Round(time.Millisecond))
	}
	srv := httptest.NewTLSServer(n)
	defer srv.Close()
	client := meetingmedia.Client{Origin: srv.URL, HTTP: srv.Client(), Token: n.token}
	ready := make(chan struct{})
	var arrived atomic.Int32
	t.Run("rooms", func(t *testing.T) {
		for i := range rooms {
			check := captionChecks[(i+rotation)%len(captionChecks)]
			t.Run(check.name, func(t *testing.T) {
				t.Parallel()
				testCaptionRoom(t, ctx, n, client, check, i == 0, func() {
					if int(arrived.Add(1)) == rooms {
						close(ready)
					}
					select {
					case <-ready:
					case <-ctx.Done():
						t.Fatal("caption readiness barrier timed out")
					}
				})
			})
		}
	})
	for len(n.captions.slots) > 0 && ctx.Err() == nil {
		time.Sleep(10 * time.Millisecond)
	}
	if len(n.captions.slots) != 0 {
		t.Fatal("room worker leaked")
	}
	t.Logf("%d rooms, %d WebRTC peers, all caption workers released", rooms, rooms*5)
}

func testCaptionRoom(t *testing.T, ctx context.Context, n *Node, client meetingmedia.Client, check captionCheck, primary bool, synchronize func()) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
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
		tracks, _ := connectMeetingLayout(t, ctx, n, room, ids[i], meetingmedia.Offer{Slot: i, StageSize: 5, SpeakerName: "Тестовый участник"}, func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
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
	if cap(n.captions.slots) == 1 && len(n.captions.slots) != 0 {
		t.Fatal("speech started without an opt-in")
	}
	_, err := client.WithAudio(&meetingmedia.AudioChannels{Send: 2, Listen: 2}).Refresh(ctx, room, ids[4], nil)
	must(err)
	must(channels[4].SendText("ru"))
	wait(1, "denied", 4)
	started := time.Now()
	for i, lang := range captionLanguages {
		must(channels[i].SendText(lang))
	}
	wait(4, "ready", -1)
	t.Logf("4 listeners, 1 shared room worker ready in %s, isolated listener denied", time.Since(started).Round(time.Millisecond))
	pcm, err := os.ReadFile(filepath.Join(os.Getenv("TAYGA_TEST_SPEECH_FIXTURES"), check.name+".pcm"))
	must(err)
	if len(pcm) == 0 {
		t.Fatal("empty fixture")
	}
	enc, err := codec.NewEncoder(codec.WithSampleRate(48000), codec.WithChannels(1), codec.WithBitrate(32000), codec.WithApplication(codec.ApplicationVoIP))
	must(err)
	// Optional local integration with the desktop test. Only use synthetic fixtures.
	var render *json.Encoder
	if path := os.Getenv("TAYGA_TEST_CAPTION_PIPE"); primary && path != "" {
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
	var first, finalized [4]time.Duration
	duration := time.Duration(len(pcm)) * time.Second / 96000
	var final [4]string
	pcm = append(pcm, make([]byte, 48000*2*5)...)
	synchronize()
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
			if msg.Speaker != ids[0] || msg.Name != "Тестовый участник" {
				t.Fatal("wrong caption speaker")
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
				finalized[ev.who] = ev.at.Sub(start) - duration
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
		t.Logf("%s %s first %s, final after clip %s: %s", check.name, captionLanguages[i], first[i].Round(time.Millisecond), finalized[i].Round(time.Millisecond), txt)
		if !strings.Contains(strings.ToLower(txt), check.words[i]) || first[i] <= 0 || first[i] > 3*time.Second || finalized[i] > 3*time.Second {
			t.Errorf("wrong, missing or delayed %s caption for %s", captionLanguages[i], check.name)
		}
	}
	if primary && os.Getenv("TAYGA_TEST_LIVE_SUMMARY") != "" {
		keep := time.NewTicker(15 * time.Second)
		defer keep.Stop()
		got := map[int]bool{}
		for len(got) < 4 {
			select {
			case <-ctx.Done():
				t.Fatalf("missing five minute summaries %v", got)
			case <-keep.C:
				for _, id := range ids[:4] {
					_, err := client.Refresh(ctx, room, id, nil)
					must(err)
				}
			case ev := <-events:
				if ev.event.Summary == "" {
					continue
				}
				if ev.who >= 4 || !strings.Contains(ev.event.Summary, "Сводка ИИ") || !strings.Contains(strings.ToLower(ev.event.Summary), check.words[0]) {
					t.Fatal("invalid recap or unauthorized recipient", ev.who)
				}
				got[ev.who] = true
			}
		}
		t.Log("verified local AI summary for four permitted listeners after", time.Since(started))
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
	t.Log("permission revoked, personal selection switched, last listener off")
}
