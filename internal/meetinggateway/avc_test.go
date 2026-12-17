// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/rtc"
)

func TestAVCRelayPacketization(t *testing.T) {
	// Includes both start code lengths and an IDR too large for one packet.
	data := []byte{0, 0, 0, 1, 0x67, 0x42, 0xc0, 0x1f, 0x91, 0, 0, 0, 1, 0x68, 0x42, 0, 0, 0, 1, 0x65}
	data = append(data, bytes.Repeat([]byte{0x74}, 4200)...)
	if !relayableIDR(data) || relayableIDR(data[9:]) || relayableIDR(data[:15]) {
		t.Fatal("wrong in-band parameter check")
	}
	for offset, value := range map[int]byte{5: 100, 6: 0, 7: 32, 13: 6, 19: 1} {
		invalid := bytes.Clone(data)
		invalid[offset] = value
		if relayableIDR(invalid) {
			t.Fatal("accepted incompatible IDR", offset)
		}
	}
	enc := newVideoEncoder("", avcCodec, "", "", nil)
	seq := uint16(65533)
	const stamp = uint32(4294967100)
	count := 0
	check(t, sendNative(avcCodec, accessUnit{timestamp: stamp, payload: data}, &seq, func(p *rtp.Packet) error {
		count++
		if len(p.Payload) > 1160 || p.SequenceNumber != uint16(65533+count) || p.Timestamp != stamp {
			t.Fatal("invalid fragment")
		}
		enc.push(p)
		return nil
	}))
	if count < 6 || len(enc.queue) != 1 || !bytes.Equal((<-enc.queue).payload, data) {
		t.Fatal("fragmentation changed NAL bytes")
	}
}

func TestAVCToMixedRoom(t *testing.T)  { testNativeToMixedRoom(t, avcCodec) }
func TestHEVCToMixedRoom(t *testing.T) { testNativeToMixedRoom(t, hevcCodec) }
func testNativeToMixedRoom(t *testing.T, codec string) {
	ffmpeg := os.Getenv("TAYGA_TEST_FFMPEG")
	if ffmpeg == "" {
		t.Skip("requires FFmpeg")
	}
	f := makeVideoRooms(t, 6, false, ffmpeg, 1, func(_ *httptest.Server, c *Config) {
		c.HDPorts = 2
	})[0]
	audio, cam := loopback(t), loopback(t)
	params, pt, count := "packetization-mode=1;profile-level-id=42e01f", uint8(rtc.CameraPT), &f.server.forwardedAVC
	if codec == hevcCodec {
		params, pt, count = "profile-id=1;level-id=93;tier-flag=0", rtc.HEVCPT, &f.server.forwardedHEVC
	}
	offer := fmt.Sprintf("%sm=audio %d RTP/AVP 0\r\nm=video %d RTP/AVP 97\r\na=rtpmap:97 %s\r\na=fmtp:97 %s\r\n", sipOffer, audio.LocalAddr().(*net.UDPAddr).Port, cam.LocalAddr().(*net.UDPAddr).Port, codec, params)
	trunk, err := f.server.negotiateSDP([]byte(offer), true)
	check(t, err)
	defer trunk.close()
	src, err := f.server.join(t.Context(), f.server.routes["7001"], trunk)
	check(t, err)
	defer src.leave()
	if src.dual.Writer(pt) == nil {
		t.Fatal("codec not negotiated", codec)
	}
	src.active.Store(true)
	check(t, src.poll(t.Context()))
	var yellow []byte
	if codec == hevcCodec {
		raw, e := exec.CommandContext(t.Context(), ffmpeg, "-v", "error", "-f", "lavfi", "-i", "color=c=yellow:s=320x180:r=30", "-frames:v", "2", "-c:v", "libx265", "-preset", "ultrafast", "-tune", "zerolatency", "-x265-params", "level-idc=3.1:pools=none:frame-threads=1:log-level=error:info=0:aud=1", "-f", "hevc", "pipe:1").Output()
		check(t, e)
		for len(raw) > 0 {
			var n []byte
			n, raw = nextNAL(raw)
			if len(n) < 2 {
				t.Fatal("bad test stream")
			}
			if n[0]>>1 == 35 {
				if len(yellow) > 0 {
					break
				}
				continue
			}
			yellow = append(yellow, 0, 0, 0, 1)
			yellow = append(yellow, n...)
		}
		if !relayableHEVC(yellow) {
			t.Fatal("no Main level 3.1 keyframe")
		}
	} else {
		yellow = videoFrame(t, ffmpeg, avcCodec, "yellow")
	}
	red := videoFrame(t, ffmpeg, vp8Codec, "red")
	v := trunk.video.incoming
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- src.runCamera(ctx, v) }()
	defer func() { cancel(); <-done }()
	var ts uint32
	send := func() {
		ts += 3000
		select {
		case v.queue <- accessUnit{timestamp: ts, payload: yellow}:
		case <-ctx.Done():
			t.Fatal("camera stalled")
		}
		time.Sleep(time.Second / 30)
	}
	for range 4 {
		send()
	}
	if count.Load() == 0 || f.server.convertedCameras.Load() != 0 {
		t.Fatal("started converter before it was needed")
	}
	_, received, _ := testVideoSource(t, f, ffmpeg, 6)
	for range 35 {
		send()
	}
	if !src.requireVP8.Load() || f.server.convertedCameras.Load() != 1 {
		t.Fatal("missing RTCP downgrade after VP8 viewer joined")
	}
	verifyVideo(t, received, ffmpeg, vp8Codec, 96, red, 210, "")
}

func TestAVCHeadersAndGap(t *testing.T) {
	params := []byte{0, 0, 0, 1, 0x67, 0x42, 0xc0, 0x1f, 0x91, 0, 0, 0, 1, 0x68, 0x42}
	slice := []byte{0, 0, 0, 1, 0x65, 7, 8}
	first := append(bytes.Clone(params), slice...)
	var cache avcHeaders
	cache.withParameters(accessUnit{payload: bytes.Clone(first)})
	u := cache.withParameters(accessUnit{payload: slice, timestamp: 123})
	if !bytes.Equal(u.payload, first) || u.timestamp != 123 {
		t.Fatal("missing cached headers")
	}
	for _, frames := range [][][]byte{
		{{0x67, 1}, {0x7c, 0x85, 2}},
		{{0x7c, 0x85, 1}, {0x7c, 0x41, 2}},
		{{0x7c, 0x85, 1}, {0x65, 2}},
		{{0x7c, 0x45, 1}},
		{{0x7c, 0xc5, 1}},
	} {
		enc := newVideoEncoder("", avcCodec, "", "", nil)
		for i, b := range frames {
			enc.push(&rtp.Packet{Header: rtp.Header{SequenceNumber: uint16(i), Timestamp: 33, Marker: i+1 == len(frames)}, Payload: b})
		}
		if len(enc.queue) > 0 {
			t.Fatal("incomplete or inconsistent FU-A forwarded", frames)
		}
	}
}

// A gap must not shift the RTP clock of every picture after the next IDR.
func TestVideoTimelineAfterPacketLoss(t *testing.T) {
	dst := loopback(t)
	conn, err := net.DialUDP("udp4", nil, dst.LocalAddr().(*net.UDPAddr))
	check(t, err)
	defer conn.Close()
	m := &meeting{server: &Server{}, trunk: &trunkMedia{video: &rtpStream{conn: conn, payload: 97}}}
	m.active.Store(true)
	track := new(webrtc.TrackRemote)
	v := newVideoEncoder("", avcCodec, "", "", nil)
	seq := uint16(65533)
	const start = uint32(4294967196)
	key := []byte{0, 0, 0, 1, 0x67, 0x42, 0xc0, 0x1f, 0x91, 0, 0, 0, 1, 0x68, 0x42, 0, 0, 0, 1, 0x65, 7, 8}
	send := func(ts uint32, b []byte) {
		check(t, sendNative(avcCodec, accessUnit{timestamp: ts, payload: b}, &seq, func(p *rtp.Packet) error { m.readNative(track, v, p); return nil }))
	}
	send(start, key)
	seq++ // lose one fragment
	send(uint32((uint64(start)+6000)&0xffffffff), []byte{0, 0, 0, 1, 0x41, 0x11})
	ts := start
	ts += 90000
	send(ts, key)
	if m.server.receivedAVC.Load() != 2 || m.video.last != ts || m.video.awaitIDR {
		t.Fatalf("expected two pictures and clock %d, got %d pictures and %d", ts, m.server.receivedAVC.Load(), m.video.last)
	}
}
