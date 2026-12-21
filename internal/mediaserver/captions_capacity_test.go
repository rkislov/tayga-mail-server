// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	codec "github.com/pion/opus"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/meetingmedia"
)

// Only track the timing of the 100 ms batches delivered to the ASR.
// A single writer owns last, while the test reads largestGap concurrently.
type timedStream struct {
	net.Conn
	last       int64
	largestGap atomic.Int64
}

func (s *timedStream) Write(p []byte) (int, error) {
	n, err := s.Conn.Write(p)
	if err == nil && n >= 6 {
		ms := int64(binary.LittleEndian.Uint32(p[2:6]))
		if gap := ms - s.last - 100; gap > s.largestGap.Load() {
			s.largestGap.Store(gap)
		}
		s.last = ms
	}
	return n, err
}

// The experimental mode supplies one independent recognizer stream per
// connection from the benchmark process. Never fall back to N child processes.
func supplyTestStreams(t *testing.T, pool *captionPool, path string, count int) []*timedStream {
	t.Helper()
	pool.cold = make(chan struct{})
	pool.warm = make(chan *captionWorker, count)
	streams := make([]*timedStream, count)
	for i := range streams {
		conn, err := net.DialTimeout("unix", path, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		file, err := conn.(*net.UnixConn).File()
		if err != nil {
			_ = conn.Close()
			t.Fatal(err)
		}
		done := make(chan struct{})
		stop := sync.OnceFunc(func() { _ = conn.Close(); _ = file.Close(); close(done) })
		t.Cleanup(stop)
		streams[i] = &timedStream{Conn: conn}
		pool.warm <- &captionWorker{stdin: streams[i], stdout: file, scan: bufio.NewScanner(file), cancel: stop, done: done}
	}
	return streams
}

// Reuse encoded input, never a recognition result. Send real-time Opus to
// each WebRTC microphone, including rooms refused by admission.
type capacityClip struct {
	name, reference string
	packets         [][]byte
	voiceTicks      int
}

func capacityClips(t *testing.T, count int, corpus string) []capacityClip {
	t.Helper()
	dir := os.Getenv("TAYGA_TEST_SPEECH_FIXTURES")
	ticks := 750
	clips := []capacityClip{
		{name: "goal", reference: "наша цель проверить качество звука"},
		{name: "topic", reference: "обсудим запуск проекта"},
		{name: "question", reference: "когда будет готов отчет"},
		{name: "decision", reference: "решили провести проверку в пятницу"},
	}
	if corpus != "" {
		dir, ticks = corpus, 1000
		b, err := os.ReadFile(filepath.Join(dir, "references.txt"))
		if err != nil {
			t.Fatal(err)
		}
		refs := strings.Split(strings.TrimSpace(string(b)), "\n")
		if len(refs) != 250 {
			t.Fatal("expected 250 references")
		}
		clips = make([]capacityClip, count)
		for i := range clips {
			clips[i] = capacityClip{name: strconv.Itoa(i), reference: refs[i]}
		}
	}
	for j := range clips {
		clip := &clips[j]
		raw, err := os.ReadFile(filepath.Join(dir, clip.name+".pcm"))
		if err != nil || len(raw) == 0 {
			t.Fatal("missing fixture", clip.name, err)
		}
		enc, err := codec.NewEncoder(codec.WithSampleRate(48000), codec.WithChannels(1), codec.WithBitrate(32000), codec.WithApplication(codec.ApplicationVoIP))
		if err != nil {
			t.Fatal(err)
		}
		const stride = voiceSamples * 2
		pcm := make([]byte, stride*ticks)
		if len(raw) > len(pcm)-stride*100 {
			t.Fatal("clip too long")
		}
		copy(pcm, raw)
		clip.voiceTicks = (len(raw) + stride - 1) / stride
		var data [1275]byte
		for i := 0; i < len(pcm); i += stride {
			n, err := enc.Encode(pcm[i:i+stride], data[:])
			if err != nil {
				t.Fatal(err)
			}
			clip.packets = append(clip.packets, append([]byte(nil), data[:n]...))
		}
	}
	return clips
}

func TestCaptionCapacity(t *testing.T) {
	v := os.Getenv("TAYGA_TEST_CAPACITY_ROOMS")
	if v == "" {
		t.Skip("opt-in local caption capacity measurement")
	}
	count, err := strconv.Atoi(v)
	if err != nil || count < 1 || count > 250 {
		t.Fatal("expected 1..250 rooms")
	}
	corpus := os.Getenv("TAYGA_TEST_CAPACITY_CORPUS")
	clips := capacityClips(t, count, corpus)
	// Keep CPU-heavy fixture encoding outside the measured interval.
	if value := os.Getenv("TAYGA_TEST_CAPTION_SETTLE"); value != "" {
		d, err := time.ParseDuration(value)
		if err != nil || d < 0 || d > 45*time.Second {
			t.Fatal("expected 0..45s settling time")
		}
		t.Logf("settle=%v", d)
		time.Sleep(d)
	}
	t.Setenv("TAYGA_GOMON_MEDIA_URL", "")
	t.Setenv("TAYGA_GOMON_MEDIA_TOKEN", "")
	duration := time.Duration(len(clips[0].packets)) * 20 * time.Millisecond
	continuous := os.Getenv("TAYGA_TEST_CONTINUOUS")
	if continuous != "" {
		duration, err = time.ParseDuration(continuous)
		if err != nil || duration < 30*time.Second || duration > 15*time.Minute || duration%(30*time.Second) != 0 || corpus == "" || os.Getenv("TAYGA_TEST_CAPTION_NODES") == "" || count != 250 {
			t.Fatal("continuous mode requires 250 corpus rooms on local nodes for 30s..15m in 30s steps")
		}
	}
	ticksTotal := int(duration / (20 * time.Millisecond))
	ctx, cancel := context.WithTimeout(t.Context(), duration+65*time.Second)
	defer cancel()

	socket := os.Getenv("TAYGA_TEST_SHARED_ASR")
	opts := Options{Listen: "127.0.0.1:0", Token: strings.Repeat("x", 32), Capacity: count,
		CaptionEngine: os.Getenv("TAYGA_TEST_CAPTIONS"), CaptionSource: "ru", CaptionModel: os.Getenv("TAYGA_TEST_SPEECH_MODEL"), CaptionTranslations: os.Getenv("TAYGA_TEST_TRANSLATIONS")}
	if socket != "" {
		opts.CaptionRooms = count
	}
	nodes := os.Getenv("TAYGA_TEST_CAPTION_NODES")
	if nodes != "" {
		for _, n := range strings.Split(nodes, ",") {
			if !strings.HasPrefix(n, "unix:///") || socket != "" {
				t.Fatal("local sockets only")
			}
		}
		opts.CaptionNodes, opts.CaptionRooms = nodes, count
		opts.CaptionEngine, opts.CaptionModel, opts.CaptionTranslations = "", "", ""
	}
	node, err := Start(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer node.Close()
	if node.captions == nil {
		t.Fatal("captions not configured")
	}
	// End of the last PCM frame in the ASR request -> response at the SFU.
	// Includes queueing, excludes publisher/VAD lookahead and UI rendering.
	var timingMu sync.Mutex
	type progress struct {
		end time.Time
		gap time.Duration
	}
	progressByRoom := map[*captionRun]progress{}
	var updates []int64
	type eventKey struct {
		speaker, text string
		ms            int64
		final         bool
	}
	type eventTiming struct{ end, phrase time.Time }
	events := map[eventKey]eventTiming{}
	mark := 0
	if nodes != "" {
		node.captions.observeBatch = func(r *captionRun, end time.Time, replies []captionResult) {
			age := time.Since(end).Microseconds()
			timingMu.Lock()
			defer timingMu.Unlock()
			v := progressByRoom[r]
			if !v.end.IsZero() {
				v.gap = max(v.gap, end.Sub(v.end)-100*time.Millisecond)
			}
			v.end = end
			progressByRoom[r] = v
			if len(replies) > 0 && replies[0].GapMS == 0 {
				updates = append(updates, age)
				if continuous != "" {
					for _, line := range replies {
						if txt := strings.TrimSpace(line.Lines["ru"]); txt != "" {
							events[eventKey{line.Speaker, txt, line.Millis, line.Final}] = eventTiming{end, r.started.Add(time.Duration(line.Millis) * time.Millisecond)}
						}
					}
				}
			}
		}
	}
	var streams []*timedStream
	if socket != "" {
		streams = supplyTestStreams(t, node.captions, socket, count)
	}
	var output []*json.Encoder
	if path := os.Getenv("TAYGA_TEST_CAPTION_PIPE"); path != "" {
		viewers := os.Getenv("TAYGA_TEST_CAPTION_VIEWERS")
		num := 1
		if viewers != "" {
			num, err = strconv.Atoi(viewers)
			if err != nil || num < 1 || num > min(8, count) {
				t.Fatal("invalid viewer count")
			}
		}
		for index := range num {
			name := path
			if viewers != "" {
				name += "." + strconv.Itoa(index)
			}
			st, err := os.Stat(name)
			if err != nil || st.Mode()&os.ModeNamedPipe == 0 {
				t.Fatal("expected a local FIFO")
			}
			file, err := os.OpenFile(name, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			output = append(output, json.NewEncoder(file))
		}
	}
	type response struct {
		i    int
		line captionEvent
		at   time.Time
	}
	inbox := make(chan response, count*64)
	channels := make([]*webrtc.DataChannel, count)
	tracks := make([]*webrtc.TrackLocalStaticRTP, count)
	ids := make([]string, count)
	for i := range count {
		ids[i] = uuid.NewString()
		local, _ := connectMeetingLayout(t, ctx, node, uuid.NewString(), ids[i], meetingmedia.Offer{Slot: 0, StageSize: 1, SpeakerName: "Тест"}, nil, func(pc *webrtc.PeerConnection) {
			dc, err := pc.CreateDataChannel(captionLabel, nil)
			if err != nil {
				t.Fatal(err)
			}
			channels[i] = dc
			dc.OnMessage(func(m webrtc.DataChannelMessage) {
				var ev captionEvent
				if json.Unmarshal(m.Data, &ev) != nil {
					t.Error("bad event")
					return
				}
				select {
				case inbox <- response{i, ev, time.Now()}:
				case <-ctx.Done():
				}
			})
		})
		tracks[i] = local[0]
	}
	wait := func(states ...string) []string {
		t.Helper()
		seen := make([]string, count)
		for n := 0; n < count; {
			select {
			case ev := <-inbox:
				for _, state := range states {
					if ev.line.State == state && seen[ev.i] == "" {
						seen[ev.i] = state
						n++
					}
				}
			case <-ctx.Done():
				t.Fatalf("timeout waiting for %v, got %d/%d", states, n, count)
			}
		}
		return seen
	}
	wait("off")
	requested := time.Now()
	for _, dc := range channels {
		if err := dc.SendText("ru"); err != nil {
			t.Fatal(err)
		}
	}
	status := wait("ready", "busy", "error")
	ready, busy := 0, 0
	for _, s := range status {
		if s == "ready" {
			ready++
		} else if s == "busy" {
			busy++
		}
	}
	t.Logf("rooms=%d ready=%d busy=%d errors=%d admission=%s shared=%t", count, ready, busy, count-ready-busy, time.Since(requested).Round(time.Millisecond), socket != "")
	// Record pressure on the bounded 20 ms audio queues, without draining them.
	node.mu.Lock()
	var active []*captionRun
	for _, r := range node.rooms {
		if run := r.mix.captions.running.Load(); run != nil {
			active = append(active, run)
		}
	}
	node.mu.Unlock()
	peaks := make([]int, len(active))
	first := make([]time.Duration, count)
	final := make([]string, count)
	atCutoff := make([]string, count)
	lateFrames := 0
	bundle := 1
	if continuous != "" {
		bundle = 3
	}
	skippedTicks := 0
	peakLateness := time.Duration(0)
	sentPackets := 0
	gaps := make([]int64, count)
	gapCount := 0
	sources := make([][][]byte, count)
	for i := range count {
		if continuous == "" {
			sources[i] = clips[i%len(clips)].packets
			continue
		}
		// Rotate through real recordings, retaining their natural pauses.
		// No replay of the 20 s padded capacity fixture between utterances.
		sources[i] = make([][]byte, 0, ticksTotal)
		var order []int
		j := i
		for len(sources[i]) < ticksTotal {
			remaining := ticksTotal - len(sources[i])
			found := false
			for range len(clips) {
				if clips[j].voiceTicks <= remaining {
					found = true
					break
				}
				j = (j + 37) % len(clips)
			}
			if !found {
				break
			}
			order = append(order, j)
			sources[i] = append(sources[i], clips[j].packets[:clips[j].voiceTicks]...)
			j = (j + 37) % len(clips)
		}
		t.Logf("playlist=%d audio_ticks=%d total_ticks=%d files=%v", i, len(sources[i]), ticksTotal, order)
		// Pad only the final fraction too short for another whole recording.
		for len(sources[i]) < ticksTotal {
			sources[i] = append(sources[i], clips[0].packets[len(clips[0].packets)-1])
		}
	}
	start := time.Now().Add(200 * time.Millisecond)
	tickReport := func(seq int) {
		timingMu.Lock()
		vals := slices.Clone(updates[mark:])
		mark = len(updates)
		timingMu.Unlock()
		var depth, alive int
		for _, r := range active {
			depth = max(depth, len(r.frames))
			if r.ctx.Err() == nil {
				alive++
			}
		}
		var p95, worst int64
		slices.Sort(vals)
		if len(vals) > 0 {
			p95 = vals[(len(vals)*95-1)/100]
			worst = vals[len(vals)-1]
		}
		within, _ := slices.BinarySearch(vals, int64(3000001))
		t.Logf("interval_s=%d alive=%d depth_ms=%d responses=%d on_time=%d p95_us=%d max_us=%d late_ticks=%d missed=%d wall_ms=%d", seq/50, alive, depth*20, len(vals), within, p95, worst, lateFrames, skippedTicks, time.Since(start).Milliseconds())
	}
	lastResult := time.Duration(0)
	keep := time.NewTicker(15 * time.Second)
	defer keep.Stop()
	ticks := time.NewTimer(time.Until(start))
	defer ticks.Stop()
	for seq := 0; seq <= ticksTotal; {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-keep.C:
			node.mu.Lock()
			for _, r := range node.rooms {
				for _, p := range r.peers {
					p.expires = time.Now().Add(peerLease)
				}
			}
			node.mu.Unlock()
		case msg := <-inbox:
			ev, i := msg.line, msg.i
			if ev.State == "error" {
				status[i] = "error"
			}
			if ev.GapMS != 0 {
				gaps[i] += ev.GapMS
				gapCount++
				continue
			}
			if ev.Text == "" {
				continue
			}
			if ev.Language != "ru" || ev.Speaker != ids[i] || ev.Name != "Тест" || status[i] != "ready" {
				t.Fatal("wrong room, speaker, language or unauthorized event", i)
			}
			if first[i] == 0 {
				first[i] = msg.at.Sub(start)
			}
			if ev.Final {
				final[i] += " " + ev.Text
				lastResult = max(lastResult, msg.at.Sub(start))
				if msg.at.Sub(start) <= duration {
					atCutoff[i] = final[i]
				}
			}
			var end, phrase int64
			if continuous != "" {
				k := eventKey{ev.Speaker, ev.Text, ev.Millis, ev.Final}
				timingMu.Lock()
				stamp, ok := events[k]
				delete(events, k)
				timingMu.Unlock()
				if !ok {
					t.Fatal("unmatched caption timestamp", i)
				}
				end = stamp.end.UnixNano()
				phrase = stamp.phrase.UnixNano()
			}
			if output != nil {
				if err := output[i*len(output)/count].Encode(struct {
					Room        int
					Start       int64
					Line        captionEvent
					End, Phrase int64
				}{i, start.UnixNano(), ev, end, phrase}); err != nil {
					t.Fatal(err)
				}
			}
		case <-ticks.C:
			if continuous != "" && seq < ticksTotal {
				elapsed := time.Since(start)
				peakLateness = max(peakLateness, elapsed-time.Duration(seq)*20*time.Millisecond)
				next := duePacket(seq, ticksTotal, elapsed)
				// Report every nominal interval even during a host stall.
				for boundary := (seq/1500 + 1) * 1500; boundary <= next; boundary += 1500 {
					skippedTicks += boundary - seq
					seq = boundary
					tickReport(seq)
				}
				skippedTicks += next - seq
				if next == ticksTotal && seq != next {
					tickReport(next)
				}
				seq = next
			}
			if seq == ticksTotal {
				if nodes != "" && time.Since(start) < duration+35*time.Second {
					pending := false
					timingMu.Lock()
					for _, r := range active {
						if r.ctx.Err() == nil && progressByRoom[r].end.Before(start.Add(duration-150*time.Millisecond)) {
							pending = true
							break
						}
					}
					timingMu.Unlock()
					if pending || (continuous != "" && time.Since(start) < duration+4*time.Second) || time.Since(start) < lastResult+250*time.Millisecond {
						ticks.Reset(100 * time.Millisecond)
						continue
					}
				}
				seq++
				break
			}
			for i, run := range active {
				peaks[i] = max(peaks[i], len(run.frames))
			}
			for i, tr := range tracks {
				payload := sources[i][seq]
				if bundle == 3 {
					payload = groupOpus(make([]byte, 0, 320), sources[i][seq:seq+3])
					if len(payload) == 0 {
						t.Fatal("invalid 60 ms Opus group", i, seq)
					}
				}
				err := tr.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: uint16(seq/bundle + 1), Timestamp: uint32(seq+1) * voiceSamples}, Payload: payload})
				if err != nil {
					t.Fatal(err)
				}
				sentPackets++
			}
			seq += bundle
			if continuous != "" && (seq%1500 == 0 || seq == ticksTotal) {
				tickReport(seq)
			}
			delay := time.Until(start.Add(time.Duration(seq) * 20 * time.Millisecond))
			if delay < 0 {
				lateFrames++
			}
			ticks.Reset(delay)
		}
	}
	if continuous != "" {
		t.Logf("source_packets=%d missed_ticks=%d peak_lateness_ms=%d", sentPackets, skippedTicks, peakLateness.Milliseconds())
		if skippedTicks != 0 || sentPackets != count*ticksTotal/bundle {
			t.Error("source missed scheduled audio")
		}
		var total int64
		for i, v := range gaps {
			total += v
			t.Logf("missing_room=%d gap_ms=%d", i, v)
		}
		t.Logf("live_gaps=%d skipped_ms=%d", gapCount, total)
		if gapCount > 0 {
			t.Error("some audio could not be transcribed in real time")
		}
	}
	if nodes != "" {
		var maxPeak int
		for _, v := range peaks {
			maxPeak = max(maxPeak, v)
		}
		t.Logf("peak_frames=%d elapsed_ms=%d last_final_ms=%d", maxPeak, time.Since(start).Milliseconds(), lastResult.Milliseconds())
		for i, line := range atCutoff {
			t.Logf("cutoff_room=%d final=%q", i, strings.TrimSpace(line))
		}
	}
	full, discontinuous, worst := 0, 0, int64(0)
	for i, peak := range peaks {
		if peak == cap(active[i].frames) {
			full++
		}
	}
	for _, stream := range streams {
		gap := stream.largestGap.Load()
		if gap > 150 {
			discontinuous++
		}
		worst = max(worst, gap)
	}
	monitored := len(streams)
	if nodes != "" {
		timingMu.Lock()
		monitored = len(progressByRoom)
		for _, r := range active {
			gap := progressByRoom[r].gap.Milliseconds()
			if gap > 150 {
				discontinuous++
			}
			worst = max(worst, gap)
		}
		values := slices.Clone(updates)
		timingMu.Unlock()
		if n := len(values); n > 0 {
			slices.Sort(values)
			within, _ := slices.BinarySearch(values, int64(3000001))
			t.Logf("updates=%d update_within3s=%d update_p95_us=%d update_max_us=%d", n, within, values[(95*n-1)/100], values[n-1])
			if within != n {
				t.Error("ASR update lag exceeded 3 seconds")
			}
		}
	}
	t.Logf("active=%d queue_full=%d monitored_streams=%d gap_over_150ms=%d worst_gap_ms=%d", len(active), full, monitored, discontinuous, worst)
	// Full reference, not just the presence of any final or a keyword.
	var received, within, finals, complete, failed int
	for i, state := range status {
		if state == "error" {
			failed++
		}
		if first[i] > 0 {
			received++
			if first[i] <= 3*time.Second {
				within++
			}
		}
		if final[i] != "" {
			finals++
		}
		check := clips[i%len(clips)]
		if continuous == "" && strings.ReplaceAll(strings.ToLower(strings.TrimSpace(final[i])), "ё", "е") == check.reference {
			complete++
		}
		t.Logf("room=%d state=%s clip=%s first_us=%d final=%q", i, state, check.name, first[i].Microseconds(), strings.TrimSpace(final[i]))
	}
	t.Logf("requested=%d first=%d within3s=%d final=%d complete=%d error=%d late_sender_ticks=%d/%d", count, received, within, finals, complete, failed, lateFrames, ticksTotal/bundle)
	if ready != count || within != count || finals != count || (corpus == "" && complete != count) || failed != 0 {
		t.Error("caption capacity target missed")
	}
}
