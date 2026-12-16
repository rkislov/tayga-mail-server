// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"encoding/binary"
	"sync"
	"sync/atomic"
	"time"

	codec "github.com/pion/opus"
	"github.com/pion/rtp"
	"github.com/tayga/tms/internal/meetingmedia"
)

const (
	voiceSamples = 960 // Opus, mono, 48 kHz, 20 ms
	voicePeriod  = 20 * time.Millisecond
	voiceQueue   = 6 * voiceSamples // bound latency even for a slow receiver
	speechFloor  = 240 * 240
)

type voiceFrame [voiceSamples]int16
type voiceSum [voiceSamples]int32

type voiceInput struct {
	// Exactly one incoming audio track per peer owns the decoder.
	decoder *codec.Decoder
	scratch []int16
	last    uint16
	seen    bool
	mu      sync.Mutex
	queue   []int16
	// The room clock is the only reader/writer of these fields.
	frame      *voiceFrame
	configured bool
	energy     int64
	speech     int
	output     *voiceEncoder
	channels   meetingmedia.AudioChannels
	speaker    atomic.Pointer[peer]
}

type voiceEncoder struct {
	enc     *codec.Encoder
	pcm     [voiceSamples * 2]byte
	payload [1275]byte
}

type roomMixer struct {
	captions  *captionRoom
	once      sync.Once
	done      chan struct{}
	groups    map[uint16]*voiceGroup
	sequence  uint16
	timestamp uint32
}

// Decode on the publisher goroutine, never under the SFU routing lock.
// A late or duplicated packet must not play twice. Opus input packets
// can be shorter or longer than the output clock's 20 ms.
func (v *voiceInput) push(packet *rtp.Packet) bool {
	if v.seen && int16(packet.SequenceNumber-v.last) <= 0 {
		return false
	}
	if v.decoder == nil {
		dec, err := codec.NewDecoderWithOutput(48000, 1)
		if err != nil {
			return false
		}
		v.decoder = &dec
		v.scratch = make([]int16, voiceQueue)
	}
	n, err := v.decoder.DecodeToInt16(packet.Payload, v.scratch)
	if err != nil || n < 1 || n > len(v.scratch) {
		return false
	}
	v.seen, v.last = true, packet.SequenceNumber
	v.enqueue(v.scratch[:n])
	return true
}

func (v *voiceInput) enqueue(samples []int16) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.queue == nil {
		v.queue = make([]int16, 0, voiceQueue)
	}
	if skip := len(v.queue) + len(samples) - voiceQueue; skip > 0 {
		v.queue = v.queue[:copy(v.queue, v.queue[skip:])]
	}
	v.queue = append(v.queue, samples...)
}

func (r *conference) ingestAudio(p *peer, packet *rtp.Packet) {
	if !p.voice.push(packet) {
		return
	}
	r.mix.once.Do(func() {
		r.mix.done = make(chan struct{})
		go func() {
			defer close(r.mix.done)
			clock := time.NewTicker(voicePeriod)
			defer clock.Stop()
			for {
				select {
				case <-r.ctx.Done():
					return
				case now := <-clock.C:
					r.mix.tick(now, r.routes.Load())
				}
			}
		}()
	})
}

// The caller has already cancelled r.ctx. A late publisher cannot start
// a clock after this barrier.
func (r *conference) stopMixer() {
	r.mix.once.Do(func() {})
	if r.mix.done != nil {
		<-r.mix.done
	}
}

func (r *conference) activeSpeaker(dst *peer) string {
	if p := dst.voice.speaker.Load(); p != nil && r.routes.Load().stages[p.slot] == p && p.channels.Load().Effective().Send&dst.channels.Load().Effective().Listen != 0 {
		return p.id
	}
	return ""
}

func (v *voiceInput) take() {
	v.mu.Lock()
	ready := len(v.queue) >= voiceSamples
	if ready {
		if v.frame == nil {
			v.frame = new(voiceFrame)
		}
		copy(v.frame[:], v.queue)
		v.queue = v.queue[:copy(v.queue, v.queue[voiceSamples:])]
	}
	v.mu.Unlock()
	v.energy = 0
	if ready {
		for _, sample := range v.frame {
			v.energy += int64(sample) * int64(sample)
		}
		v.energy /= voiceSamples
		// Near-silence from an open microphone is not a contributor.
		// Avoid separate mix-minus encodes just for Opus comfort noise.
		if v.energy < 32*32 {
			v.energy = 0
		}
	}
	if v.energy >= speechFloor {
		v.speech = min(5, v.speech+1)
	} else {
		v.speech = max(0, v.speech-1)
	}
}

// Ignore clicks. Prefer a sustained challenger and hold the current tile
// through brief pauses, without letting a departed session keep its slot.
func (m *voiceGroup) selectSpeaker(now time.Time, routes *routeTable, listen uint16) {
	current := m.active
	if current != nil && (routes.stages[current.slot] != current || current.voice.channels.Send&listen == 0) {
		current = nil
	}
	var best *peer
	for _, p := range routes.stages {
		if p == nil {
			continue
		}
		v := &p.voice
		if v.energy < speechFloor || v.channels.Send&listen == 0 {
			continue
		}
		if p == current {
			m.lastSpeech = now
		}
		if v.speech >= 3 && (best == nil || v.energy > best.voice.energy) {
			best = p
		}
	}
	if best != nil && best != current && (current == nil || now.Sub(m.switched) >= 800*time.Millisecond &&
		(now.Sub(m.lastSpeech) >= 200*time.Millisecond || best.voice.energy > current.voice.energy*3 && best.voice.speech >= 5)) {
		current = best
		m.switched, m.lastSpeech = now, now
	}
	if now.Sub(m.lastSpeech) > 1800*time.Millisecond {
		current = nil
	}
	m.active = current
}

// Sum in int32 (500 full-scale inputs fit), subtract the listener in
// full precision, then clamp once. Never send the listener its own mic.
func (e *voiceEncoder) encode(sum *voiceSum, exclude *voiceFrame) []byte {
	if e.enc == nil {
		var err error
		e.enc, err = codec.NewEncoder(codec.WithSampleRate(48000), codec.WithChannels(1), codec.WithBitrate(32000), codec.WithApplication(codec.ApplicationVoIP))
		if err != nil {
			return nil
		}
	}
	for i, s := range sum {
		if exclude != nil {
			s -= int32(exclude[i])
		}
		binary.LittleEndian.PutUint16(e.pcm[i*2:], uint16(max(-32768, min(32767, s))))
	}
	n, err := e.enc.Encode(e.pcm[:], e.payload[:])
	if err != nil {
		return nil
	}
	return e.payload[:n]
}

// Participants sharing an input mask also share a speaker decision and
// an encoder. A source on several matching channels contributes only once.
type voiceGroup struct {
	active               *peer
	lastSpeech, switched time.Time
	used                 bool
	encoder              voiceEncoder
	sum                  voiceSum
	count                int
	payload              []byte
}

func (g *voiceGroup) prepare(now time.Time, routes *routeTable, listen uint16) {
	g.selectSpeaker(now, routes, listen)
	g.count, g.payload = 0, nil
	if len(routes.mixTargets) == 0 {
		return
	}
	clear(g.sum[:])
	for _, p := range routes.stages {
		if p == nil || p.voice.energy == 0 || p.voice.channels.Send&listen == 0 {
			continue
		}
		g.count++
		for i, s := range p.voice.frame {
			g.sum[i] += int32(s)
		}
	}
}

func (g *voiceGroup) packet(v *voiceInput) []byte {
	if g.count == 0 {
		return []byte{0xf8, 0xff, 0xfe}
	}
	if v.energy != 0 && v.channels.Send&v.channels.Listen != 0 {
		if g.count == 1 {
			return []byte{0xf8, 0xff, 0xfe}
		}
		if v.output == nil {
			v.output = new(voiceEncoder)
		}
		return v.output.encode(&g.sum, v.frame)
	}
	if g.payload == nil {
		g.payload = g.encoder.encode(&g.sum, nil)
	}
	return g.payload
}

func (m *roomMixer) tick(now time.Time, routes *routeTable) {
	if m.groups == nil {
		m.groups = make(map[uint16]*voiceGroup)
	}
	sound, changed := false, false
	for _, p := range routes.stages {
		if p == nil {
			continue
		}
		v := &p.voice
		channels := p.channels.Load().Effective()
		if !v.configured || v.channels != channels {
			// Discard pending data and codec history on a channel change.
			if v.configured && v.channels.Send != channels.Send {
				v.mu.Lock()
				v.queue = v.queue[:0]
				v.mu.Unlock()
				v.speech = 0
			}
			changed = changed || v.configured
			v.configured = true
			v.channels = channels
		}
		v.take()
		sound = sound || v.energy > 0 && channels.Send != 0
		if m.groups[channels.Listen] == nil {
			m.groups[channels.Listen] = new(voiceGroup)
		}
		m.groups[channels.Listen].used = true
	}
	for listen, g := range m.groups {
		if !g.used {
			delete(m.groups, listen)
			continue
		}
		g.used = false
		if changed {
			g.encoder.enc = nil
		}
		g.prepare(now, routes, listen)
	}
	for _, p := range routes.stages {
		if p == nil {
			continue
		}
		if changed {
			p.voice.output = nil
		}
		p.voice.speaker.Store(m.groups[p.voice.channels.Listen].active)
	}
	if m.captions != nil {
		m.captions.capture(now, routes.stages)
	}
	m.timestamp += voiceSamples
	if !sound {
		return
	}
	m.sequence++
	for _, dst := range routes.mixTargets {
		v := &dst.voice
		payload := m.groups[v.channels.Listen].packet(v)
		if len(payload) == 0 {
			continue
		}
		packet := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 111, Timestamp: m.timestamp, SequenceNumber: m.sequence}, Payload: payload}
		dst.receives[0][audioMedia].forward(nil, 1, &packet, audioMedia)
	}
}
