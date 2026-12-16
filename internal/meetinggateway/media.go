// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"context"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
)

// Strip all trunk extensions. The SFU accepts only local VP8 publications.
func (m *meeting) publishCamera(ctx context.Context) error {
	video := m.trunk.video
	var wire [2048]byte
	for ctx.Err() == nil {
		n, e := video.conn.Read(wire[:])
		if e != nil {
			return e
		}
		var p rtp.Packet
		if p.Unmarshal(wire[:n]) != nil || p.Version != 2 || p.PayloadType != video.payload || len(p.Payload) == 0 || len(p.Payload) > 1400 {
			continue
		}
		if video.incoming != nil {
			video.incoming.push(&p)
			continue
		}
		var codec codecs.VP8Packet
		if _, err := codec.Unmarshal(p.Payload); err != nil {
			continue
		}
		p.Header = rtp.Header{Version: 2, SequenceNumber: p.SequenceNumber, Timestamp: p.Timestamp, Marker: p.Marker}
		if err := m.camera.WriteRTP(&p); err != nil {
			return err
		}
	}
	return ctx.Err()
}

type cameraOutput struct {
	slot               atomic.Int32
	mu                 sync.Mutex
	source             *webrtc.TrackRemote
	ssrc, offset, last uint32
	sequence, inputSeq uint16
	started            bool
}

func (c *cameraOutput) selectSlot(slot int) {
	if c.slot.Load() == int32(slot) {
		return
	}
	c.mu.Lock()
	c.slot.Store(int32(slot))
	c.source = nil
	c.mu.Unlock()
}

func (m *meeting) sendVideo(stream *rtpStream, packet *rtp.Packet) error {
	if !m.active.Load() {
		return nil
	}
	// Encoders can still have frames buffered just after the source stopped.
	if stream == m.trunk.video && m.video.slot.Load() < 0 {
		return nil
	}
	if stream == m.trunk.slides && (m.slides.slot.Load() < 0 || m.trunk.floor != nil && !m.trunk.floor.ready.Load()) {
		return nil
	}
	packet.PayloadType = stream.payload
	b, e := packet.Marshal()
	if e != nil {
		return e
	}
	_, e = stream.conn.Write(b)
	return e
}

func (m *meeting) readCamera(track *webrtc.TrackRemote, camera *cameraOutput, stream *rtpStream) {
	var slot int32
	if _, e := fmt.Sscanf(track.StreamID(), "slot-%d", &slot); e != nil {
		return
	}
	var requested time.Time

	for {
		p, _, e := track.ReadRTP()
		if e != nil {
			return
		}
		if !m.active.Load() || slot != camera.slot.Load() || stream == m.trunk.slides && m.trunk.floor != nil && !m.trunk.floor.ready.Load() {
			continue
		}
		camera.mu.Lock()
		if slot != camera.slot.Load() {
			camera.mu.Unlock()
			continue
		}
		if camera.source != track {
			var codec codecs.VP8Packet
			raw, e := codec.Unmarshal(p.Payload)
			if e != nil || !isVP8Key(raw) || codec.S == 0 || codec.PID != 0 {
				camera.mu.Unlock()
				if time.Since(requested) > time.Second {
					_ = m.pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: uint32(track.SSRC())}})
					requested = time.Now()
				}
				continue
			}
			// A new remote speaker has an unrelated RTP clock. Keep one
			// continuous timeline for the lifetime of the transcoder.
			if !camera.started {
				camera.started = true
				camera.ssrc = rand.Uint32()
				camera.sequence = uint16(rand.Uint32())
				camera.last = rand.Uint32()
			}
			camera.source = track
			camera.offset = camera.last + 3000 - p.Timestamp
			camera.inputSeq = p.SequenceNumber - 1
		}
		// Preserve gaps in the sequence. Otherwise a lost fragment would
		// look like a complete access unit to the depacketizer.
		delta := p.SequenceNumber - camera.inputSeq
		if int16(delta) <= 0 || int32(p.Timestamp+camera.offset-camera.last) < 0 {
			camera.mu.Unlock()
			continue
		}
		camera.inputSeq = p.SequenceNumber
		camera.sequence += delta
		camera.last = p.Timestamp + camera.offset
		p.Header = rtp.Header{Version: 2, SSRC: camera.ssrc, SequenceNumber: camera.sequence, Timestamp: camera.last, Marker: p.Marker, PayloadType: stream.payload}
		if stream.outgoing != nil {
			stream.outgoing.push(p)
		} else {
			_ = m.sendVideo(stream, p)
		}
		camera.mu.Unlock()
	}
}
