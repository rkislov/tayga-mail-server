// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/pion/webrtc/v4"
)

const captionLabel = "tayga-captions-v1"

var captionLanguages = [...]string{"ru", "en", "zh", "ar"}

var captionGapWarning = map[string]string{
	"ru": "[Пропуск в стенограмме из-за перегрузки]",
	"en": "[Transcript gap due to overload]",
	"zh": "[过载导致转录缺失]",
	"ar": "[فجوة في النص بسبب الحمل الزائد]",
}

var captionRestartWarning = map[string]string{
	"ru": "[При восстановлении субтитров часть реплики могла пропасть]",
	"en": "[Some speech may be missing after caption recovery]",
	"zh": "[字幕恢复期间可能遗漏部分语音]",
	"ar": "[قد يفوت جزء من الكلام أثناء استعادة الترجمة]",
}

func languageBit(code string) uint32 {
	for i, c := range captionLanguages {
		if c == code {
			return 1 << i
		}
	}
	return 0
}

type captionPool struct {
	cluster                             *speechCluster
	observeBatch                        func(*captionRun, time.Time, []captionResult) // optional local benchmark hook
	summaryModel                        string
	engine, model, translations, source string
	slots                               chan struct{}
	cold                                chan struct{}
	warm                                chan *captionWorker
	idle                                atomic.Int32
	preload                             sync.WaitGroup
}

func newCaptionPool(o Options) (*captionPool, error) {
	if o.CaptionNodes == "" && o.CaptionEngine == "" && o.CaptionModel == "" && o.CaptionTranslations == "" && o.CaptionWarm == 0 {
		return nil, nil
	}
	if o.CaptionRooms == 0 {
		o.CaptionRooms = 4
	}
	if o.CaptionSource == "" {
		o.CaptionSource = "ru"
	}
	if o.CaptionNodes != "" {
		if o.CaptionWarm != 0 || o.CaptionEngine != "" || o.CaptionTranslations != "" || o.CaptionModel != "" || (o.CaptionSource != "ru" && o.CaptionSource != "en") || o.CaptionRooms < 1 || o.CaptionRooms > 250 {
			return nil, errors.New("caption nodes require a separate room limit and no local worker settings")
		}
		c, err := newSpeechCluster(o)
		if err != nil {
			return nil, err
		}
		return &captionPool{cluster: c, slots: make(chan struct{}, o.CaptionRooms), cold: make(chan struct{}, o.CaptionRooms), source: o.CaptionSource, summaryModel: o.SummaryModel}, nil
	}
	if o.CaptionWarm < 0 || o.CaptionWarm > min(8, o.CaptionRooms) {
		return nil, errors.New("invalid live caption reserve")
	}
	if o.CaptionEngine == "" || (o.CaptionSource != "ru" && o.CaptionSource != "en") || o.CaptionRooms < 1 || o.CaptionRooms > 250 || !filepath.IsAbs(o.CaptionTranslations) {
		return nil, errors.New("invalid live caption settings")
	}
	if err := validateGigaAM(o.CaptionEngine, o.CaptionModel); err != nil {
		return nil, err
	}
	for _, lang := range captionLanguages {
		if lang == "en" {
			continue
		}
		path := "en_" + lang
		if lang == o.CaptionSource {
			path = lang + "_en"
		}
		for _, name := range []string{"sentencepiece.model", "model/model.bin"} {
			if info, err := os.Stat(filepath.Join(o.CaptionTranslations, path, name)); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
				return nil, errors.New("missing caption model: " + path + "/" + name)
			}
		}
	}
	return &captionPool{
		summaryModel: o.SummaryModel, engine: o.CaptionEngine, model: o.CaptionModel, translations: o.CaptionTranslations, source: o.CaptionSource,
		slots: make(chan struct{}, o.CaptionRooms),
		cold:  make(chan struct{}, o.CaptionRooms-o.CaptionWarm),
		warm:  make(chan *captionWorker),
	}, nil
}

type captionRoom struct {
	ctx       context.Context
	pool      *captionPool
	mu        sync.Mutex
	listeners map[*peer]*captionListener
	running   atomic.Pointer[captionRun]
	audience  []*peer // webinar cascades have audio slots but no local publishers
}
type captionListener struct {
	dc      *webrtc.DataChannel
	lang    string
	changed time.Time
	since   time.Time
}
type captionRun struct {
	started   time.Time
	ctx       context.Context
	cancel    context.CancelFunc
	frames    chan captionFrame
	queued    atomic.Int32
	languages atomic.Uint32
	ready     bool // under captionRoom.mu
}
type captionFrame struct {
	at     time.Time
	tracks []captionTrack
}
type captionTrack struct {
	name string
	id   string
	pcm  voiceFrame
}
type captionEvent struct {
	GapMS   int64  `json:"gap_ms,omitempty"`
	Voice   int    `json:"voice,omitempty"`
	Name    string `json:"name,omitempty"`
	Speaker string `json:"speaker,omitempty"`
	Millis  int64  `json:"ms,omitempty"`
	Summary string `json:"summary,omitempty"`

	State    string `json:"state,omitempty"`
	Language string `json:"lang,omitempty"`
	Text     string `json:"text,omitempty"`
	Final    bool   `json:"final,omitempty"`
	Active   bool   `json:"active,omitempty"`
}

func (pool *captionPool) room(ctx context.Context, cascade bool, stage int) *captionRoom {
	h := &captionRoom{pool: pool, ctx: ctx, listeners: make(map[*peer]*captionListener)}
	if cascade {
		for slot := 0; slot < stage; slot++ {
			h.audience = append(h.audience, &peer{slot: slot})
		}
	}
	return h
}

// One SFU-originated stream per room, one language per authenticated peer.
// A client can request a language but never supply a line to another peer.
func (h *captionRoom) bind(p *peer, dc *webrtc.DataChannel) {
	dc.OnClose(func() { h.remove(p, dc) })
	dc.OnOpen(func() {
		h.mu.Lock()
		if h.ctx.Err() != nil || p.captionsClosed.Load() || h.listeners[p] != nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
			h.mu.Unlock()
			_ = dc.Close()
			return
		}
		sub := &captionListener{dc: dc}
		h.listeners[p] = sub
		h.status(sub, "off")
		h.mu.Unlock()
	})
	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		if !msg.IsString || len(msg.Data) > 3 || len(msg.Data) < 2 {
			_ = dc.Close()
			return
		}
		lang := string(msg.Data)
		if lang == "off" {
			lang = ""
		} else if languageBit(lang) == 0 {
			_ = dc.Close()
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		sub := h.listeners[p]
		if sub == nil || sub.dc != dc || p.captionsClosed.Load() {
			return
		}
		if lang != "" && p.channels.Load().Effective().Listen&1 == 0 {
			h.status(sub, "denied")
			return
		}
		if lang != "" && time.Since(sub.changed) < 150*time.Millisecond {
			h.status(sub, h.state(sub))
			return
		}
		if sub.lang == lang {
			h.status(sub, h.state(sub))
			return
		}
		sub.changed = time.Now()
		if sub.lang == "" {
			sub.since = sub.changed
		}
		sub.lang = lang
		h.update(sub)
	})
}
func (h *captionRoom) remove(p *peer, dc *webrtc.DataChannel) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if sub := h.listeners[p]; sub != nil && (dc == nil || dc == sub.dc) {
		delete(h.listeners, p)
		if sub.lang != "" {
			h.update(nil)
		}
	}
}
func (h *captionRoom) revoke(p *peer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if sub := h.listeners[p]; sub != nil && sub.lang != "" {
		sub.lang = ""
		h.update(nil)
		h.status(sub, "denied")
	}
}
func (h *captionRoom) state(s *captionListener) string {
	if s.lang == "" {
		return "off"
	}
	if r := h.running.Load(); r != nil && r.ready {
		return "ready"
	}
	return "loading"
}
func (h *captionRoom) status(s *captionListener, code string) {
	s.send(captionEvent{State: code, Language: s.lang, Active: h.running.Load() != nil})
}
func (s *captionListener) send(e captionEvent) {
	if s.dc.ReadyState() != webrtc.DataChannelStateOpen {
		return
	}
	// Discard replaceable live revisions under pressure, but reserve space
	// for transcript lines and control events. A stalled reader must see
	// the channel close instead of continuing with silent transcript gaps.
	queued := s.dc.BufferedAmount()
	if queued > 16<<10 && e.Text != "" && !e.Final {
		return
	}
	data, err := json.Marshal(e)
	if err != nil || queued+uint64(len(data)) > 128<<10 || s.dc.SendText(string(data)) != nil {
		_ = s.dc.Close()
	}
}

// Called under h.mu. Never start ASR without a request. Discard all audio
// and recognizer state when the last listener leaves or loses floor access.
func (h *captionRoom) update(changed *captionListener) {
	var mask uint32
	for _, s := range h.listeners {
		mask |= languageBit(s.lang)
	}
	r := h.running.Load()
	switch {
	case mask == 0 && r != nil:
		h.running.Store(nil)
		r.cancel()
	case mask != 0 && r == nil:
		select {
		case h.pool.slots <- struct{}{}:
		default:
			if changed != nil {
				changed.lang = ""
				h.status(changed, "busy")
			}
			return
		}
		ctx, cancel := context.WithCancel(h.ctx)
		r = &captionRun{started: time.Now(), ctx: ctx, cancel: cancel, frames: make(chan captionFrame, transcriptFrames)}
		r.languages.Store(mask)
		h.running.Store(r)
		go h.work(r)
	default:
		if r != nil {
			r.languages.Store(mask)
		}
		if changed != nil {
			h.status(changed, h.state(changed))
		}
		return
	}
	for _, s := range h.listeners {
		h.status(s, h.state(s))
	}
}

// Mixer thread only. Include main-floor senders, never a private language
// channel. No encoding, disk, IPC, or network waits on the 20 ms clock.
func (h *captionRoom) capture(now time.Time, stages []*peer) {
	r := h.running.Load()
	if r == nil {
		return
	}
	if len(h.audience) > 0 {
		stages = h.audience
		for _, p := range stages {
			p.voice.take()
		}
	}
	// Keep independent streams. Select the loudest concurrent inputs under
	// overload without routing any private channel into the recognizer.
	var active [8]*peer
	count := 0
	for _, p := range stages {
		if p == nil || p.voice.energy == 0 || p.voice.frame == nil || (p.voice.configured && p.voice.channels.Send&1 == 0) || p.channels.Load().Effective().Send&1 == 0 || p.captionsClosed.Load() {
			continue
		}
		i := count
		for i > 0 && active[i-1].voice.energy < p.voice.energy {
			if i < len(active) {
				active[i] = active[i-1]
			}
			i--
		}
		if i < len(active) {
			active[i] = p
			count = min(len(active), count+1)
		}
	}
	f := captionFrame{at: now, tracks: make([]captionTrack, count)}
	for i, p := range active[:count] {
		id := p.id
		if id == "" {
			id = "slot-" + strconv.Itoa(p.slot)
		}
		f.tracks[i] = captionTrack{id: id, name: p.name, pcm: *p.voice.frame}
	}
	r.enqueue(f)
}

const captionTrackStride = 36 + voiceSamples*2*5

// Each tick contains up to 5 × 8 different sources. Silence pads the
// unoccupied 20 ms frames, so a change of speaker never shifts the clock.
type captionBatch struct {
	first  time.Time
	ticks  int
	tracks map[string]int
	data   []byte
}

func (b *captionBatch) push(f captionFrame, start time.Time, mask byte) []byte {
	if b.ticks == 0 {
		b.first = f.at
		b.tracks = make(map[string]int)
		b.data = make([]byte, 6, 6+len(f.tracks)*captionTrackStride)
	}
	for _, t := range f.tracks {
		if len(t.id) > 36 || t.id == "" {
			continue
		}
		offset, exists := b.tracks[t.id]
		if !exists {
			offset = len(b.data)
			b.tracks[t.id] = offset
			b.data = append(b.data, make([]byte, captionTrackStride)...)
			copy(b.data[offset:offset+36], t.id)
		}
		off := offset + 36 + b.ticks*voiceSamples*2
		for i, x := range t.pcm {
			binary.LittleEndian.PutUint16(b.data[off+2*i:], uint16(x))
		}
	}
	b.ticks++
	if b.ticks < 5 {
		return nil
	}
	b.ticks = 0
	b.data[0], b.data[1] = mask, byte(len(b.tracks))
	binary.LittleEndian.PutUint32(b.data[2:], uint32(max(0, b.first.Sub(start).Milliseconds())))
	return b.data
}

type captionResult struct {
	interrupted bool
	GapMS       int64     `json:"gap_ms,omitempty"`
	Vector      []float32 `json:"vector,omitempty"`
	voice       int
	name        string
	Lines       map[string]string `json:"lines"`
	Speaker     string            `json:"speaker"`
	Millis      int64             `json:"ms"`
	Final       bool              `json:"final"`
}

func (h *captionRoom) publish(r *captionRun, result captionResult) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.running.Load() != r || r.ctx.Err() != nil {
		return
	}
	for p, s := range h.listeners {
		if s.lang == "" || p.captionsClosed.Load() || p.channels.Load().Effective().Listen&1 == 0 {
			continue
		}
		if s.since.After(r.started.Add(time.Duration(result.Millis) * time.Millisecond)) {
			continue
		}
		if result.interrupted {
			s.send(captionEvent{Millis: result.Millis, Language: s.lang, Text: captionRestartWarning[s.lang], Final: true, Active: true})
			continue
		}
		if result.GapMS > 0 {
			s.send(captionEvent{GapMS: result.GapMS, Millis: result.Millis, Language: s.lang, Text: captionGapWarning[s.lang], Final: true, Active: true})
			continue
		}
		text := strings.TrimSpace(result.Lines[s.lang])
		if text == "" || len(text) > 3072 || !utf8.ValidString(text) {
			continue
		}
		s.send(captionEvent{Speaker: result.Speaker, Voice: result.voice, Name: result.name, Millis: result.Millis, Language: s.lang, Text: text, Final: result.Final, Active: true})
	}
}
func (h *captionRoom) work(r *captionRun) {
	defer func() {
		r.cancel()
		<-h.pool.slots
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.running.Load() != r {
			return
		}
		h.running.Store(nil)
		for _, s := range h.listeners {
			code := "off"
			if s.lang != "" {
				code = "error"
				s.lang = ""
			}
			h.status(s, code)
		}
	}()
	c := captionConnection{room: h, run: r}
	defer c.close()
	if !c.connect("") {
		return
	}
	// Queues share one recognition pass. Only live drafts may be coalesced.
	delivery := newCaptionDelivery()
	go delivery.deliver(r.ctx, func(line captionResult) { h.publish(r, line) })
	var batch captionBatch
	voices := microphoneVoices{}
	type phraseKey struct {
		speaker string
		ms      int64
	}
	labels := make(map[phraseKey]int)
	names := make(map[string]string)
	var lines []speechLine
	window := r.started
	tick := time.NewTicker(5 * time.Minute)
	defer tick.Stop()
	accept := func(pcm, data []byte) bool {
		var replies []captionResult
		if string(data) != "[]" && (json.Unmarshal(data, &replies) != nil || len(replies) > 128) {
			return false
		}
		if h.pool.observeBatch != nil {
			end := r.started.Add(time.Duration(binary.LittleEndian.Uint32(pcm[2:])+100) * time.Millisecond)
			h.pool.observeBatch(r, end, replies)
		}
		for _, reply := range replies {
			if reply.Millis < 0 || reply.Millis > time.Since(r.started).Milliseconds()+200 || len(reply.Speaker) > 36 {
				return false
			}
			if reply.GapMS != 0 {
				if reply.GapMS < 100 || reply.GapMS > 5000 || reply.GapMS%100 != 0 || len(replies) != 1 ||
					!delivery.put(captionResult{Millis: reply.Millis, GapMS: reply.GapMS, Final: true}) {
					return false
				}
				continue
			}
			if reply.Speaker == "" {
				return false
			}
			key := phraseKey{reply.Speaker, reply.Millis}
			if reply.Final && len(reply.Vector) > 0 {
				if len(labels) >= 512 {
					clear(labels)
				}
				labels[key] = voices.assign(reply.Speaker, reply.Vector)
			}
			reply.name, reply.voice = names[reply.Speaker], labels[key]
			if !delivery.put(reply) {
				return false
			}
			if text := strings.TrimSpace(reply.Lines[h.pool.source]); reply.Final && text != "" && len(text) <= 3072 && len(lines) < 1500 {
				lines = append(lines, speechLine{start: reply.Millis, speaker: voiceID(reply.Speaker, reply.voice), text: text})
			}
		}
		c.prefix.accept(pcm, replies, h.pool.source)
		return true
	}
	for {
		select {
		case <-r.ctx.Done():
			return
		case now := <-tick.C:
			if len(lines) > 0 {
				go h.summarize(r, window, lines, maps.Clone(names))
			}
			lines = nil
			window = now
		case f := <-r.frames:
			r.queued.Add(-int32(len(f.tracks)))
			for _, track := range f.tracks {
				if track.name != "" && len(names) < 1024 {
					names[track.id] = track.name
				}
			}
			pcm := batch.push(f, r.started, byte(r.languages.Load()))
			if pcm == nil {
				continue
			}
			if !c.send(pcm, delivery, accept) {
				return
			}
		}
	}
}
