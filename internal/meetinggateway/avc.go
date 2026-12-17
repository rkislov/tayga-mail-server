// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"bytes"
	"context"
	"math/rand/v2"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/rtc"
)

// FU-A fragments must be consecutive and identify the same coded NAL.
func (v *videoEncoder) avcFU(p *rtp.Packet) bool {
	if len(p.Payload) < 3 {
		return false
	}
	h := p.Payload[1]
	start, end := h&0x80 != 0, h&0x40 != 0
	nalu := p.Payload[0]&0x60 | h&31
	if h&31 == 0 || h&31 >= 24 || start && end || p.Marker && !end {
		return false
	}
	if start != (v.avcFragment == 0) || !start && v.avcFragment != nalu {
		return false
	}
	v.avcFragment = nalu
	if end {
		v.avcFragment = 0
	}
	return true
}

// nextNAL walks Annex B access units without copying the coded slices.
func nextNAL(b []byte) (nal, rest []byte) {
	i := bytes.Index(b, []byte{0, 0, 1})
	if i < 0 {
		return nil, nil
	}
	b = b[i+3:]
	j := bytes.Index(b, []byte{0, 0, 1})
	if j < 0 {
		return b, nil
	}
	end := j
	if end > 0 && b[end-1] == 0 {
		end--
	}
	return b[:end], b[j:]
}

// Require an in-band constrained Baseline SPS (level <= 3.1), PPS and
// complete IDR before relaying. Neither SDP alone nor a single FU suffices.
func relayableIDR(b []byte) bool {
	var sps, pps, idr bool
	for len(b) > 0 {
		var nal []byte
		nal, b = nextNAL(b)
		if len(nal) < 2 || nal[0]&128 != 0 {
			return false
		}
		switch nal[0] & 31 {
		case 7:
			if len(nal) < 5 || nal[1] != 0x42 || nal[2]&0x40 == 0 || nal[3] == 0 || nal[3] > 31 {
				return false
			}
			sps = true
		case 8:
			pps = true
		case 5:
			idr = true
		}
	}
	return sps && pps && idr
}

// Some terminals send SPS/PPS only once. Keep a bounded, per-call copy
// for subscribers joining later and for the first frame sent to FFmpeg.
type avcHeaders struct {
	sps, pps []byte
}

func (h *avcHeaders) withParameters(u accessUnit) accessUnit {
	var sps, pps []byte
	for b := u.payload; len(b) > 0; {
		var nal []byte
		nal, b = nextNAL(b)
		if len(nal) < 2 || len(nal) > 4096 {
			continue
		}
		switch nal[0] & 31 {
		case 7:
			sps = nal
		case 8:
			pps = nal
		}
	}
	if sps != nil && pps != nil {
		h.sps = append(h.sps[:0], sps...)
		h.pps = append(h.pps[:0], pps...)
	} else if sps == nil && pps == nil && len(h.sps) > 0 && len(u.payload)+len(h.sps)+len(h.pps)+8 <= maxVideoBytes {
		data := make([]byte, 0, len(u.payload)+len(h.sps)+len(h.pps)+8)
		data = append(data, 0, 0, 0, 1)
		data = append(data, h.sps...)
		data = append(data, 0, 0, 0, 1)
		data = append(data, h.pps...)
		u.payload = append(data, u.payload...)
	}
	return u
}

// Preserve the compressed slices but rebuild headers and fragments at
// both trust boundaries, without forwarding sender extensions or SSRC.
func sendNative(codec string, frame accessUnit, seq *uint16, send func(*rtp.Packet) error) error {
	const mtu = 1160
	b := frame.payload
	packet := rtp.Packet{Header: rtp.Header{Version: 2, Timestamp: frame.timestamp}}
	write := func(data []byte, marker bool) error {
		*seq++
		packet.SequenceNumber, packet.Marker, packet.Payload = *seq, marker, data
		return send(&packet)
	}
	for len(b) > 0 {
		var nal []byte
		nal, b = nextNAL(b)
		if len(nal) == 0 {
			return errWire
		}
		if len(nal) <= mtu {
			if err := write(nal, len(b) == 0); err != nil {
				return err
			}
			continue
		}
		if codec == hevcCodec {
			// RFC 7798 FU, no DONL. Preserve NAL layer and temporal ID.
			fragment := make([]byte, mtu)
			fragment[0], fragment[1] = nal[0]&0x81|(49<<1), nal[1]
			typ := nal[0] >> 1 & 63
			for i := 2; i < len(nal); {
				n := copy(fragment[3:], nal[i:])
				fragment[2] = typ
				if i == 2 {
					fragment[2] |= 128
				}
				i += n
				if i == len(nal) {
					fragment[2] |= 64
				}
				if err := write(fragment[:3+n], i == len(nal) && len(b) == 0); err != nil {
					return err
				}
			}
			continue
		}
		pay := codecs.H264Payloader{DisableStapA: true}
		fragments := pay.Payload(mtu, nal)
		if len(fragments) == 0 {
			return errWire
		}
		for i, frag := range fragments {
			if err := write(frag, len(b) == 0 && i == len(fragments)-1); err != nil {
				return err
			}
		}
	}
	return nil
}

// Start FFmpeg only when a consumer requires VP8. This transition is
// one-way for a publication; it cannot oscillate as viewers join and leave.
func (m *meeting) runCamera(ctx context.Context, v *videoEncoder) error {
	frame, err := v.nextKey(ctx)
	if err != nil {
		return err
	}
	seq := uint16(rand.Uint32())
	var headers avcHeaders
	var hevcParams hevcHeaders
	pt, count, valid := uint8(rtc.CameraPT), &m.server.forwardedAVC, relayableIDR
	cache := headers.withParameters
	if v.input == hevcCodec {
		pt, count, valid = rtc.HEVCPT, &m.server.forwardedHEVC, relayableHEVC
		cache = hevcParams.withParameters
	}
	writer := m.dual.Writer(pt)
	if writer != nil {
		v.relay.Store(&m.server.relayPressure)
	}
	for writer != nil {
		key := v.isKey(frame)
		if key {
			frame = cache(frame)
			// Existing native viewers can keep receiving complete pictures
			// until the first frame that the VP8 encoder can use.
			if m.requireVP8.Load() || !valid(frame.payload) {
				break
			}
		}
		if err = sendNative(v.input, frame, &seq, writer.WriteRTP); err != nil {
			return err
		}
		m.lastVideo.Store(time.Now().UnixNano())
		count.Add(1)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case frame = <-v.queue:
		}
	}
	v.relay.Store(nil)
	m.server.convertedCameras.Add(1)
	return v.runFrom(ctx, frame, func(p *rtp.Packet) error {
		seq++
		p.SequenceNumber = seq
		return m.writeCamera(p)
	})
}

func (c *cameraOutput) switchTo(track *webrtc.TrackRemote, p *rtp.Packet, direct, hd bool) {
	if !c.started {
		c.started = true
		c.ssrc = rand.Uint32()
		c.sequence = uint16(rand.Uint32())
		c.outputSeq = uint16(rand.Uint32())
		c.last = rand.Uint32()
		if hd {
			c.last = p.Timestamp - 3000
		}
	}
	c.source, c.direct = track, direct
	c.awaitIDR = false
	c.first = c.last + 3000
	c.offset = c.first - p.Timestamp
	c.inputSeq = p.SequenceNumber - 1
}

// Called with camera.mu held. The assembler belongs to one WebRTC track.
// Reject partial pictures after a gap until the next complete IDR.
func (m *meeting) readNative(track *webrtc.TrackRemote, assembler *videoEncoder, p *rtp.Packet) {
	c := &m.video
	valid, count := relayableIDR, &m.server.receivedAVC
	if assembler.input == hevcCodec {
		valid, count = relayableHEVC, &m.server.receivedHEVC
	}
	same := c.source == track && c.direct && c.nativeCodec == assembler.input
	if same {
		delta := int16(p.SequenceNumber - c.inputSeq)
		if delta <= 0 || int32(p.Timestamp+c.offset-c.last) < 0 {
			return
		}
		if delta != 1 {
			c.awaitIDR = true
		}
		c.inputSeq = p.SequenceNumber
	}
	assembler.push(p)
	if !p.Marker {
		return
	}
	select {
	case u := <-assembler.queue:
		if !same {
			if !valid(u.payload) {
				return
			}
			c.switchTo(track, p, true, true)
			c.nativeCodec = assembler.input
			c.useEncoder(m.trunk.video, assembler.input)
			c.inputSeq = p.SequenceNumber
		} else if c.awaitIDR {
			// Recover on the same timeline; do not compress the gap.
			if !valid(u.payload) {
				return
			}
			c.awaitIDR = false
		}
		u.timestamp += c.offset
		c.last = u.timestamp
		if c.encoder != nil {
			c.encoder.enqueue(u)
			return
		}
		if sendNative(assembler.input, u, &c.outputSeq, func(out *rtp.Packet) error {
			out.SSRC = c.ssrc
			return m.sendVideo(m.trunk.video, out)
		}) == nil {
			count.Add(1)
		}
	default:
		c.awaitIDR = true
	}
}
