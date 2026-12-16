// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/pion/opus"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/zaf/g711"
)

const (
	frameSamples = 160 // 20 ms G.711, 8 kHz mono
	frameTime    = 20 * time.Millisecond
)

type voiceFrame [frameSamples]int16
type voiceLane struct{ pcm chan voiceFrame }
type voiceMixer struct {
	mu     sync.Mutex
	inputs map[*voiceLane]bool
}

func (m *meeting) readVoice(track *webrtc.TrackRemote) {
	decoder, err := opus.NewDecoderWithOutput(8000, 1)
	if err != nil {
		return
	}
	lane := &voiceLane{pcm: make(chan voiceFrame, 6)}
	mixer := &m.mixer
	mixer.mu.Lock()
	if mixer.inputs == nil {
		mixer.inputs = make(map[*voiceLane]bool)
	}
	mixer.inputs[lane] = true
	mixer.mu.Unlock()
	defer func() { mixer.mu.Lock(); delete(mixer.inputs, lane); mixer.mu.Unlock() }()
	var out [960]int16
	var frame voiceFrame
	var used int
	var raw [2048]byte
	var p rtp.Packet
	for {
		size, _, e := track.Read(raw[:])
		if e != nil {
			return
		}
		if !m.active.Load() || p.Unmarshal(raw[:size]) != nil || len(p.Payload) == 0 {
			continue
		}
		n, e := decoder.DecodeToInt16(p.Payload, out[:])
		if e != nil || n < 1 {
			continue
		}
		for _, sample := range out[:n] {
			frame[used] = sample
			used++
			if used == frameSamples {
				select {
				case lane.pcm <- frame:
				default:
				}
				used = 0
			}
		}
	}
}

// Small meetings expose one track per remote participant. A windowed room
// delivers its own mix-minus. The local microphone is never looped back.
func (m *voiceMixer) mix(pt uint8, payload []byte) {
	var sum [frameSamples]int32
	m.mu.Lock()
	for lane := range m.inputs {
		select {
		case frame := <-lane.pcm:
			for i, x := range frame {
				sum[i] += int32(x)
			}
		default:
		}
	}
	m.mu.Unlock()
	for i, v := range sum {
		x := int16(max(-32768, min(32767, v)))
		if pt == 8 {
			payload[i] = g711.EncodeAlawFrame(x)
		} else {
			payload[i] = g711.EncodeUlawFrame(x)
		}
	}
}

func (m *meeting) playVoice(ctx context.Context) error {
	audio := m.trunk.audio
	p := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: audio.payload, SequenceNumber: uint16(rand.Uint32()), Timestamp: rand.Uint32(), SSRC: rand.Uint32(), Marker: true}, Payload: make([]byte, frameSamples)}
	var raw [172]byte
	var previous time.Time
	tick := time.NewTicker(frameTime)
	defer tick.Stop()
	for {
		var now time.Time
		select {
		case <-ctx.Done():
			return ctx.Err()
		case now = <-tick.C:
		}
		// A busy scheduler can coalesce ticks. Cover up to two missed
		// packets, then advance the RTP clock without an unbounded burst.
		due := 1
		if !previous.IsZero() {
			due = max(1, int(now.Sub(previous).Round(frameTime)/frameTime))
		}
		previous = now
		if due > 3 {
			p.Timestamp += uint32(due-3) * frameSamples
			due = 3
			p.Marker = true
		}
		for range due {
			m.mixer.mix(audio.payload, p.Payload)
			n, err := p.MarshalTo(raw[:])
			if err != nil {
				return err
			}
			if _, err = audio.conn.Write(raw[:n]); err != nil {
				return err
			}
			p.Timestamp += frameSamples
			p.SequenceNumber++
			p.Marker = false
		}
	}
}

// Match only the signed zero code points of each G.711 law. Never use an
// amplitude threshold here: a quiet speaker must not be mistaken for mute.
func digitalSilence(pt uint8, data []byte) bool {
	zero := byte(0x7f)
	if pt == 8 {
		zero = 0x55
	}
	for _, sample := range data {
		if sample&0x7f != zero {
			return false
		}
	}
	return true
}

func (m *meeting) publishVoice(ctx context.Context) error {
	// Neither G.711 law carries audio above 4 kHz. Keep WebRTC's 48 kHz
	// clock but avoid analyzing and encoding the high bands introduced by
	// interpolation, even when hundreds of lines carry speech at once.
	enc, err := opus.NewEncoder(opus.WithChannels(1), opus.WithSampleRate(48000),
		opus.WithBandwidth(opus.BandwidthNarrowband), opus.WithBitrate(24000), opus.WithComplexity(1), opus.WithVBR(false))
	if err != nil {
		return err
	}
	audio := m.trunk.audio
	var wire [2048]byte
	var pcm [frameSamples * 6]float32
	var compressed [1275]byte
	var aggregate [2550]byte
	var first, filled, quiet int
	var expectedTimestamp uint32
	var prev float32
	var lastSSRC uint32
	var lastSeq uint16
	var started bool
	var packet rtp.Packet
	out := rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: uint16(rand.Uint32()), Timestamp: rand.Uint32(), Marker: true}}
	for ctx.Err() == nil {
		_ = audio.conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		n, e := audio.conn.Read(wire[:])
		if e != nil {
			return e
		}
		if packet.Unmarshal(wire[:n]) != nil || packet.Version != 2 || packet.PayloadType != audio.payload || len(packet.Payload) == 0 || len(packet.Payload) > 960 {
			continue
		}
		if started && packet.SSRC == lastSSRC && int16(packet.SequenceNumber-lastSeq) <= 0 {
			continue
		}
		if !started || lastSSRC != packet.SSRC || packet.SequenceNumber != lastSeq+1 || packet.Timestamp != expectedTimestamp {
			quiet = 0
			first = 0
			filled = 0
			prev = 0
			out.Timestamp = packet.Timestamp * 6
			out.Marker = true
		}
		started, lastSSRC, lastSeq = true, packet.SSRC, packet.SequenceNumber
		expectedTimestamp = packet.Timestamp + uint32(len(packet.Payload))
		// Preserve the RTP timeline during digital mute. Flush the encoder
		// first, then send a quiet packet every 200 ms. Resume immediately
		// on the first non-zero sample without a sequence-number gap.
		if len(packet.Payload) == frameSamples && digitalSilence(audio.payload, packet.Payload) {
			if quiet >= 2 && first == 0 && filled == 0 {
				quiet = (quiet + 1) % 10
				out.Timestamp += frameSamples * 6
				out.Marker = true
				continue
			}
			quiet++
		} else {
			quiet = 0
		}
		for _, x := range packet.Payload {
			var sample float32
			if audio.payload == 0 {
				sample = float32(g711.DecodeUlawFrame(x)) / 32768
			} else {
				sample = float32(g711.DecodeAlawFrame(x)) / 32768
			}
			// Linear interpolation across both sample and packet boundaries.
			step := (sample - prev) / 6
			for i := 1; i <= 6; i++ {
				pcm[filled] = prev + step*float32(i)
				filled++
			}
			prev = sample
			if filled != len(pcm) {
				continue
			}
			size, e := enc.EncodeFloat32(pcm[:], compressed[:])
			if e != nil {
				return e
			}
			filled = 0
			if first == 0 {
				first = copy(aggregate[:], compressed[:size])
				continue
			}
			if first != size || aggregate[0] != compressed[0] || compressed[0]&3 != 0 {
				return errors.New("incompatible Opus packet duration")
			}
			aggregate[0] |= 1 // Two equal-length 20 ms frames, one Opus TOC.
			copy(aggregate[first:], compressed[1:size])
			out.Payload = aggregate[:first+size-1]
			first = 0
			if e = m.mic.WriteRTP(&out); e != nil {
				return e
			}
			out.Timestamp += 1920
			out.SequenceNumber++
			out.Marker = false
		}
	}
	return ctx.Err()
}
