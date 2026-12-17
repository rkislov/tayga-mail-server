// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"bytes"
	"context"
	"net"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/rtc"
)

func TestHEVCRelayBackpressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var stats relayPressure
		v := newVideoEncoder("", hevcCodec, "", "", nil)
		v.relay.Store(&stats)
		p := accessUnit{payload: []byte{0, 0, 0, 1, 2, 1, 1}}
		for range cap(v.queue) {
			v.enqueue(p)
		}
		go func() { time.Sleep(time.Millisecond); <-v.queue }()
		v.enqueue(p)
		if len(v.queue) != cap(v.queue) || v.waitForKey || stats.bursts.Load() != 1 || stats.timeouts.Load() != 0 {
			t.Fatal("short burst broke prediction chain")
		}
		now := time.Now()
		v.enqueue(p)
		if !v.waitForKey || stats.timeouts.Load() != 1 || time.Since(now) > time.Second/120 {
			t.Fatal("stalled relay not bounded")
		}
	})
}

func TestHEVCRelay(t *testing.T) {
	// Main tier, Main profile, with an emulation-prevention byte.
	sps := []byte{1, 1, 0, 0, 3, 0, 4, 5, 6, 7, 8, 9, 10, 93}
	key := []byte{0, 0, 0, 1, 40, 1}
	key = append(key, bytes.Repeat([]byte{0xaa}, 4500)...)
	frame := func(sps []byte) []byte {
		b := []byte{0, 0, 0, 1, 64, 1, 1, 0, 0, 0, 1, 66, 1}
		b = append(b, sps...)
		b = append(b, 0, 0, 0, 1, 68, 1, 3)
		return append(b, key...)
	}
	whole := frame(sps)
	if !relayableHEVC(whole) || relayableHEVC(key) || relayableHEVC(whole[7:]) || relayableHEVC(frame(sps[:8])) {
		t.Fatal("HEVC key detection")
	}
	for _, i := range []int{1, len(sps) - 1} {
		bad := bytes.Clone(sps)
		bad[i]++
		if relayableHEVC(frame(bad)) {
			t.Fatal("accepted Main10 or excessive level")
		}
	}
	var headers hevcHeaders
	headers.withParameters(accessUnit{payload: bytes.Clone(whole)})
	got := headers.withParameters(accessUnit{payload: key, timestamp: 51})
	if !bytes.Equal(whole, got.payload) || got.timestamp != 51 {
		t.Fatal("parameter sets lost")
	}
	recv := newVideoEncoder("", hevcCodec, "", "", nil)
	seq := uint16(65532)
	check(t, sendNative(hevcCodec, got, &seq, func(p *rtp.Packet) error {
		if len(p.Payload) > 1160 || p.Timestamp != 51 {
			t.Fatal("invalid HEVC RTP packet")
		}
		recv.push(p)
		return nil
	}))
	if len(recv.queue) != 1 || !bytes.Equal((<-recv.queue).payload, whole) {
		t.Fatal("HEVC round trip")
	}
}

func TestHEVCFragments(t *testing.T) {
	var invalid = [][][]byte{
		{{98, 1, 0x94, 1}}, // marker on start
		{{98, 1, 0x54, 2}}, // orphan end
		{{98, 1, 0xd4, 1}},
		{{98, 1, 0x94, 1}, {98, 1, 0x53, 2}},
		{{98, 1, 0x94, 1}, {98, 2, 0x54, 2}},
		{{98, 1, 0x94, 1}, {40, 1, 2}},
		{{98, 1, 0x94, 1}, {98, 1, 0x14, 2}},
		{{40, 0, 3}}, {{40, 9, 3}}, {{168, 1, 3}}, {{100, 1, 3}},
		{{96, 1, 0, 3, 64, 1, 2, 0, 3, 66, 1}},
		{{96, 1, 0, 3, 64, 1, 2, 0, 3, 98, 1, 1}},
	}
	for i, packets := range invalid {
		v := newVideoEncoder("", hevcCodec, "", "", nil)
		for j, b := range packets {
			v.push(&rtp.Packet{Header: rtp.Header{Timestamp: 4, SequenceNumber: uint16(j), Marker: j == len(packets)-1}, Payload: b})
		}
		if len(v.queue) != 0 {
			t.Errorf("accepted invalid packet sequence %d", i)
		}
	}
	v := newVideoEncoder("", hevcCodec, "", "", nil)
	v.push(&rtp.Packet{Header: rtp.Header{Marker: true}, Payload: []byte{96, 1, 0, 3, 64, 1, 2, 0, 3, 66, 1, 3}})
	if len(v.queue) != 1 || !bytes.Equal((<-v.queue).payload, []byte{0, 0, 0, 1, 64, 1, 2, 0, 0, 0, 1, 66, 1, 3}) {
		t.Fatal("bad aggregation")
	}
}

func TestHEVCNegotiation(t *testing.T) {
	s := &Server{pool: &videoPool{}}
	m := &meeting{server: s, trunk: &trunkMedia{hd: make(chan struct{}), video: &rtpStream{codec: hevcCodec}}}
	if m.cameraFormats() != (rtc.CameraSet{HEVC: true}) {
		t.Fatal("old workers cannot translate H.264 to H.265")
	}
	s.pool.directH26x = true
	if m.cameraFormats() != (rtc.CameraSet{HEVC: true, AVC: true}) {
		t.Fatal("single-pass not enabled")
	}
	s.forceVideoTranscode = true
	if m.cameraFormats() != (rtc.CameraSet{}) {
		t.Fatal("forced transcode bypassed")
	}
	s.forceVideoTranscode = false
	m.trunk.video.parameterSets = []byte{1}
	if m.cameraFormats() != (rtc.CameraSet{}) {
		t.Fatal("out-of-band parameters")
	}
	m.trunk.video = &rtpStream{codec: avcCodec, profile: "high"}
	if m.cameraFormats() != (rtc.CameraSet{}) {
		t.Fatal("High bypassed transcoder")
	}
}

// A single output changes HEVC -> AVC bypass -> VP8. Verify that only
// the selected encoder can send and that old jobs are stopped on switch.
func TestHEVCOutputSwitch(t *testing.T) {
	exe := os.Getenv("TAYGA_TEST_FFMPEG")
	if exe == "" {
		t.Skip("requires FFmpeg")
	}
	dst := loopback(t)
	conn, err := net.DialUDP("udp4", nil, dst.LocalAddr().(*net.UDPAddr))
	check(t, err)
	defer conn.Close()
	base := newVideoEncoder(exe, vp8Codec, avcCodec, "baseline", nil)
	base.hd = true
	stream := &rtpStream{codec: avcCodec, conn: conn, outgoing: base, payload: 97}
	m := &meeting{server: &Server{}, trunk: &trunkMedia{video: stream}}
	m.active.Store(true)
	c := &m.video
	c.changed = make(chan struct{}, 1)
	c.ssrc = 777
	c.outputSeq = 65534
	c.source = new(webrtc.TrackRemote)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	done := make(chan error, 1)
	go func() { done <- m.runCameraOutput(ctx, stream) }()
	defer func() { cancel(); <-done }()
	last, ssrc := c.outputSeq, c.ssrc
	for round, codec := range []string{hevcCodec, vp8Codec} {
		key := videoFrame(t, exe, codec, "blue")
		if codec == vp8Codec {
			key = key[44:]
		}
		ts := uint32(3000 + round*90000)
		c.mu.Lock()
		c.first = ts
		c.useEncoder(stream, codec)
		encoder := c.encoder
		c.mu.Unlock()
		for i := range 6 {
			select {
			case encoder.queue <- accessUnit{timestamp: ts + uint32(i)*3000, payload: key}:
			case <-ctx.Done():
				t.Fatal("encoder stalled")
			}
		}
		check(t, dst.SetReadDeadline(time.Now().Add(4*time.Second)))
		var data [2048]byte
		for {
			n, e := dst.Read(data[:])
			check(t, e)
			var p rtp.Packet
			check(t, p.Unmarshal(data[:n]))
			if p.PayloadType != 97 || p.SSRC != c.ssrc || p.SequenceNumber != last+1 || p.SSRC != ssrc {
				t.Fatal("RTP discontinuity")
			}
			last = p.SequenceNumber
			if p.Timestamp >= ts && p.Marker {
				break
			}
		}
		c.mu.Lock()
		c.useEncoder(stream, avcCodec)
		active := c.encoder
		c.mu.Unlock()
		if active != nil {
			t.Fatal("compatible speaker kept encoder")
		}
	}
}
