// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/pion/webrtc/v4"
)

const captionLabel = "tayga-captions-v1"

var captionLanguages = [...]string{"ru", "en", "zh", "ar"}

func languageBit(code string) uint32 {
	for i, c := range captionLanguages {
		if c == code {
			return 1 << i
		}
	}
	return 0
}

type captionPool struct {
	engine, model, translations, source string
	slots                               chan struct{}
}

func newCaptionPool(o Options) (*captionPool, error) {
	if o.CaptionEngine == "" && o.CaptionModel == "" && o.CaptionTranslations == "" {
		return nil, nil
	}
	if o.CaptionRooms == 0 {
		o.CaptionRooms = 4
	}
	if o.CaptionSource == "" {
		o.CaptionSource = "ru"
	}
	if o.CaptionEngine == "" || languageBit(o.CaptionSource) == 0 || o.CaptionRooms < 1 || o.CaptionRooms > 250 || !filepath.IsAbs(o.CaptionTranslations) {
		return nil, errors.New("invalid live caption settings")
	}
	if err := validateSpeech(o.CaptionEngine, o.CaptionModel); err != nil {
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
	return &captionPool{engine: o.CaptionEngine, model: o.CaptionModel, translations: o.CaptionTranslations, source: o.CaptionSource, slots: make(chan struct{}, o.CaptionRooms)}, nil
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
}
type captionRun struct {
	ctx       context.Context
	cancel    context.CancelFunc
	frames    chan captionFrame
	languages atomic.Uint32
	ready     bool // under captionRoom.mu
}
type captionFrame struct {
	at  time.Time
	pcm voiceFrame
}
type captionEvent struct {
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
	if s.dc.ReadyState() != webrtc.DataChannelStateOpen || s.dc.BufferedAmount() > 16384 {
		return
	}
	data, err := json.Marshal(e)
	if err == nil {
		_ = s.dc.SendText(string(data))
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
		r = &captionRun{ctx: ctx, cancel: cancel, frames: make(chan captionFrame, 75)}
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
	var sum voiceSum
	for _, p := range stages {
		if p == nil || p.voice.energy == 0 || p.voice.frame == nil || (p.voice.configured && p.voice.channels.Send&1 == 0) || p.channels.Load().Effective().Send&1 == 0 || p.captionsClosed.Load() {
			continue
		}
		for i, s := range p.voice.frame {
			sum[i] += int32(s)
		}
	}
	var f captionFrame
	f.at = now
	for i, x := range sum {
		f.pcm[i] = int16(max(-32768, min(32767, x)))
	}
	select {
	case r.frames <- f:
	default:
	} // discard excess, never stall media
}

type captionResult struct {
	Lines map[string]string `json:"lines"`
	Final bool              `json:"final"`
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
		text := strings.TrimSpace(result.Lines[s.lang])
		if text == "" || len(text) > 3072 || !utf8.ValidString(text) {
			continue
		}
		s.send(captionEvent{Language: s.lang, Text: text, Final: result.Final, Active: true})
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
	cmd := exec.CommandContext(r.ctx, h.pool.engine, h.pool.model, h.pool.translations, h.pool.source)
	cmd.Dir = h.pool.translations
	cmd.Env = []string{"LANG=C", "PATH=/usr/bin:/bin", "OMP_NUM_THREADS=1", "OPENBLAS_NUM_THREADS=1", "TOKENIZERS_PARALLELISM=false"}
	cmd.Stderr = io.Discard
	cmd.WaitDelay = time.Second
	in, err := cmd.StdinPipe()
	if err != nil {
		return
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return
	}
	defer out.Close()
	if cmd.Start() != nil {
		return
	}
	defer func() { r.cancel(); _ = cmd.Wait() }()
	scan := bufio.NewScanner(out)
	scan.Buffer(make([]byte, 4096), 32768)
	deadline := time.AfterFunc(20*time.Second, r.cancel)
	defer deadline.Stop()
	if !scan.Scan() || scan.Text() != "ready" || !deadline.Stop() {
		return
	}
	h.mu.Lock()
	if h.running.Load() != r {
		h.mu.Unlock()
		return
	}
	r.ready = true
	for _, s := range h.listeners {
		if s.lang != "" {
			h.status(s, "ready")
		}
	}
	h.mu.Unlock()
	// Batches of 100 ms. Bound the total pending PCM to 1.5 s. A stalled or
	// dead adapter cannot block routing, leave an open pipe or build a backlog.
	var pcm [1 + voiceSamples*2*5]byte
	pos := 1
	for {
		select {
		case <-r.ctx.Done():
			return
		case f := <-r.frames:
			if time.Since(f.at) > 1500*time.Millisecond {
				pos = 1
				continue
			}
			for _, sample := range f.pcm {
				binary.LittleEndian.PutUint16(pcm[pos:], uint16(sample))
				pos += 2
			}
			if pos != len(pcm) {
				continue
			}
			pos = 1
			pcm[0] = byte(r.languages.Load())
			deadline.Reset(6 * time.Second)
			if _, err := in.Write(pcm[:]); err != nil || !scan.Scan() || !deadline.Stop() {
				return
			}
			if scan.Text() == "{}" {
				continue
			}
			var reply captionResult
			if json.Unmarshal(scan.Bytes(), &reply) != nil {
				return
			}
			h.publish(r, reply)
		}
	}
}
