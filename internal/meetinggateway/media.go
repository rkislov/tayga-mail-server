// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/rtc"
)

func (m *meeting) writeCamera(p *rtp.Packet) error {
	err := m.camera.WriteRTP(p)
	if err == nil && p.Marker {
		m.lastVideo.Store(time.Now().UnixNano())
	}
	return err
}

// Strip trunk extensions. H.26x streams enter the bounded camera assembler.
func (m *meeting) publishCamera(ctx context.Context) error {
	video := m.trunk.video
	var source uint32
	order := videoReorder{borrowed: true}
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
			if source != p.SSRC {
				source = p.SSRC
				order = videoReorder{borrowed: true}
			}
			order.push(&p, &m.server.trunkRepair, func(packet *rtp.Packet) {
				if video.incoming.push(packet) {
					// A complete camera frame counts as activity even on mute.
					m.lastVideo.Store(time.Now().UnixNano())
				}
			}, nil)
			continue
		}
		var codec codecs.VP8Packet
		if _, err := codec.Unmarshal(p.Payload); err != nil {
			continue
		}
		p.Header = rtp.Header{Version: 2, SequenceNumber: p.SequenceNumber, Timestamp: p.Timestamp, Marker: p.Marker}
		if err := m.writeCamera(&p); err != nil {
			return err
		}
	}
	return ctx.Err()
}

type cameraOutput struct {
	direct, awaitIDR   bool
	nativeCodec        string
	encoder            *videoEncoder
	changed            chan struct{}
	outputSeq          uint16
	first              uint32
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
	c.setEncoder(nil)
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
	var assembler *videoEncoder
	var order videoReorder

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
		mime := track.Codec().MimeType
		if !strings.EqualFold(mime, webrtc.MimeTypeVP8) {
			codec := ""
			if p.PayloadType == rtc.CameraPT && strings.EqualFold(mime, webrtc.MimeTypeH264) {
				codec = avcCodec
			}
			if p.PayloadType == rtc.HEVCPT && strings.EqualFold(mime, webrtc.MimeTypeH265) {
				codec = hevcCodec
			}
			if camera == &m.video && codec != "" && m.dual.Writer(p.PayloadType) != nil {
				if assembler == nil || assembler.input != codec {
					assembler = newVideoEncoder("", codec, "", "", nil)
					order = videoReorder{}
				}
				if camera.source != track || !camera.direct {
					order = videoReorder{}
				}
				var missing uint16
				var count uint16
				order.push(p, &m.server.repair, func(packet *rtp.Packet) { m.readNative(track, assembler, packet) }, func(start, n uint16) { missing, count = start, n })
				if count > 0 {
					camera.mu.Unlock()
					_ = m.pc.WriteRTCP([]rtcp.Packet{&rtcp.TransportLayerNack{
						MediaSSRC: uint32(track.SSRC()), Nacks: []rtcp.NackPair{{PacketID: missing, LostPackets: rtcp.PacketBitmap((1 << (count - 1)) - 1)}},
					}})
					continue
				}
			}
			camera.mu.Unlock()
			continue
		}
		if camera.source != track || camera.direct {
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
			camera.switchTo(track, p, false, stream.outgoing != nil && stream.outgoing.hd)
			camera.useEncoder(stream, vp8Codec)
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
		if camera.encoder != nil {
			camera.encoder.push(p)
		} else if stream.outgoing != nil {
			stream.outgoing.push(p)
		} else {
			_ = m.sendVideo(stream, p)
		}
		camera.mu.Unlock()
	}
}
