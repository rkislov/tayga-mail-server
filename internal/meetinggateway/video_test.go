// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/sdp/v3"
	"github.com/tayga/tms/internal/meetings"
)

func videoFrame(t *testing.T, ffmpeg, codec, color string) []byte {
	return profiledFrame(t, ffmpeg, codec, color, "baseline")
}

func profiledFrame(t *testing.T, ffmpeg, codec, color, profile string) []byte {
	t.Helper()
	args := []string{"-v", "error", "-nostdin", "-f", "lavfi", "-i", "color=c=" + color + ":s=320x180:r=15", "-frames:v", "1", "-threads", "1"}
	switch codec {
	case avcCodec:
		args = append(args, "-c:v", "libx264", "-profile:v", profile, "-level:v", "3.1", "-f", "h264")
	case hevcCodec:
		args = append(args, "-c:v", "libx265", "-preset", "ultrafast", "-x265-params", "pools=none:frame-threads=1:log-level=error", "-f", "hevc")
	default:
		args = append(args, "-c:v", "libvpx", "-f", "ivf")
	}
	b, err := exec.CommandContext(t.Context(), ffmpeg, append(args, "pipe:1")...).Output()
	check(t, err)
	return b
}

func sendToSFU(t *testing.T, track interface{ WriteRTP(*rtp.Packet) error }, n uint16, frame []byte) {
	t.Helper()
	check(t, track.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, Marker: true, PayloadType: 96, SSRC: 99, SequenceNumber: n, Timestamp: uint32(n) * 6000}, Payload: append([]byte{0x10}, frame[44:]...)}))
}

func testVideoSource(t *testing.T, f fixture, ffmpeg string, stage int) (*meeting, *net.UDPConn, *net.UDPConn) {
	t.Helper()
	camera, audio := loopback(t), loopback(t)
	offer := fmt.Sprintf("%sm=audio %d RTP/AVP 0\r\nm=video %d RTP/AVP 96\r\na=rtpmap:96 VP8/90000\r\n", sipOffer, audio.LocalAddr().(*net.UDPAddr).Port, camera.LocalAddr().(*net.UDPAddr).Port)
	trunk, err := f.server.negotiateSDP([]byte(offer), true)
	check(t, err)
	t.Cleanup(trunk.close)
	local, err := f.server.join(t.Context(), f.server.routes[f.source], trunk)
	check(t, err)
	t.Cleanup(local.leave)
	local.active.Store(true)
	remote := 1 - local.admission.Slot
	request := meetings.StateRequest{MediaState: meetings.MediaState{Mic: true, Camera: true, Screen: true}}
	if stage > 20 {
		request.Subscriptions = meetings.SubscriptionSlots{remote}
		remote = 0
	}
	local.video.selectSlot(remote)
	_, err = f.svc.Sync(t.Context(), f.guest, f.id, local.admission.Session, request)
	check(t, err)
	return local, camera, audio
}

// Decode the actual packets, not just their payload type. The central pixel
// distinguishes the two color sources even when the decoder scales images.
func verifyVideo(t *testing.T, conn *net.UDPConn, ffmpeg, codec string, pt uint8, ivf []byte, want int, profile string) {
	t.Helper()
	v := newVideoEncoder(ffmpeg, codec, "", "", nil)
	check(t, conn.SetReadDeadline(time.Now().Add(140*time.Millisecond)))
	var raw [2048]byte
	var stream bytes.Buffer
	if codec == vp8Codec {
		stream.Write(ivf[:32])
	}
	nframes := 0
	for {
		n, _, e := conn.ReadFromUDP(raw[:])
		if os.IsTimeout(e) {
			break
		}
		check(t, e)
		var p rtp.Packet
		check(t, p.Unmarshal(raw[:n]))
		if p.PayloadType != pt {
			t.Fatal("wrong video payload type", p.PayloadType)
		}
		v.push(&p)
		select {
		case frame := <-v.queue:
			if codec == vp8Codec {
				b := binary.LittleEndian.AppendUint32(nil, uint32(len(frame.payload)))
				b = binary.LittleEndian.AppendUint64(b, uint64(nframes))
				stream.Write(b)
			}
			stream.Write(frame.payload)
			nframes++
		default:
		}
	}
	if nframes < 3 {
		t.Fatalf("%s PT=%d expected Y=%d, only %d frames", codec, pt, want, nframes)
	}
	if codec == avcCodec {
		checkAVCProfile(t, stream.Bytes(), profile)
	}
	format := map[string]string{avcCodec: "h264", hevcCodec: "hevc", vp8Codec: "ivf"}[codec]
	cmd := exec.CommandContext(t.Context(), ffmpeg, "-v", "error", "-nostdin", "-f", format, "-i", "pipe:0", "-vf", "crop=2:2,format=yuv420p", "-frames:v", "1", "-f", "rawvideo", "pipe:1")
	cmd.Stdin = &stream
	b, e := cmd.Output()
	check(t, e)
	if len(b) < 4 || int(b[0]) < want-12 || int(b[0]) > want+12 {
		t.Fatalf("%s PT=%d incorrect color, want %d got %v", codec, pt, want, b)
	}
	t.Logf("%s PT=%d: %d RTP frames; verified decoded Y=%d", codec, pt, nframes, b[0])
}

func checkAVCProfile(t *testing.T, raw []byte, profile string) {
	t.Helper()
	// Inspect profile_idc of the encoded SPS, independently of SDP.
	i := bytes.Index(raw, []byte{0, 0, 1, 0x67})
	want := map[string]byte{"baseline": 66, "high": 100}[profile]
	if i < 0 || i+4 >= len(raw) || raw[i+4] != want {
		t.Fatalf("H264 stream does not use requested profile %s", profile)
	}
	t.Logf("H264 %s profile, SPS profile_idc=%d", profile, raw[i+4])
}

// For the separate H.323 adapter fixture the caller echoes the red camera.
// The presentation is white and must travel over another RTP session.
func TestSIPH323Video(t *testing.T) {
	if os.Getenv("TAYGA_TEST_H323_VIDEO") != "1" {
		t.Skip("requires isolated H.323 endpoint on loopback")
	}
	ffmpeg := os.Getenv("TAYGA_TEST_FFMPEG")
	if ffmpeg == "" {
		t.Fatal("missing TAYGA_TEST_FFMPEG")
	}
	f := makeVideoFixture(t, 6, true, ffmpeg)
	local, cam, audio := testVideoSource(t, f, ffmpeg, 6)
	red, white := videoFrame(t, ffmpeg, vp8Codec, "red"), videoFrame(t, ffmpeg, vp8Codec, "white")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	t.Log("GATEWAY_READY 127.0.0.1:5068 extension 7001")
	var remote string
	for remote == "" {
		select {
		case <-ctx.Done():
			t.Fatal("no incoming call")
		case <-time.After(100 * time.Millisecond):
		}
		st, e := f.svc.State(ctx, f.guest, f.id, local.admission.Session, meetings.MediaState{Mic: true, Camera: true, Screen: true})
		check(t, e)
		for _, p := range st.Participants {
			if p.ID != local.admission.Session && p.Camera {
				remote = p.ID
			}
		}
	}
	// Exercise a real G.711 source and keep the camera alive after the
	// presentation has ended, so the H.239 peer can verify independent close.
	go func() { _ = local.publishVoice(ctx) }()
	audioDest := local.trunk.audio.conn.LocalAddr().(*net.UDPAddr)
	signal := tone(0, 700)
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	var frame uint16
	for i := uint16(1); i <= 550; i++ {
		<-tick.C
		sendPacket(t, audio, audioDest, i, 0, uint32(i)*160, signal)
		if i == 400 {
			_, err := f.svc.State(ctx, f.guest, f.id, local.admission.Session, meetings.MediaState{Mic: true, Camera: true})
			check(t, err)
		}
		if i*15/50 > frame {
			frame++
			sendToSFU(t, local.camera, frame, red)
			if i >= 40 && i < 400 {
				sendToSFU(t, local.screen, frame, white)
			}
		}
	}
	verifyVideo(t, cam, ffmpeg, vp8Codec, 96, red, 81, "")
	check(t, f.svc.Leave(f.owner, f.id, remote))
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		f.server.mu.Lock()
		busy := f.server.busy["7001"]
		f.server.mu.Unlock()
		if !busy {
			break
		}
		if time.Now().After(end) {
			t.Fatal("gateway did not initiate hangup")
		}
	}
	t.Log("H.323 camera echo returned through the SFU, moderator disconnected the remote party")
}

func TestVideoNegotiation(t *testing.T) {
	s := Server{listen: netip.MustParseAddrPort("127.0.0.1:5068"), peer: netip.MustParseAddrPort("127.0.0.1:5070"), ffmpeg: "/test/ffmpeg", transcodes: make(chan struct{}, 1)}
	offer := sipOffer + "m=audio 23000 RTP/AVP 8\r\nm=video 23002 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=fmtp:96 packetization-mode=1;profile-level-id=64001f\r\n"
	media, e := s.negotiateSDP([]byte(offer), true)
	check(t, e)
	if media.video == nil || media.video.profile != "high" {
		t.Fatal("missing High profile")
	}
	overflow, e := s.negotiateSDP([]byte(offer), true)
	check(t, e)
	if overflow.video != nil {
		t.Fatal("unbounded transcodes")
	}
	overflow.close()
	media.close()
	for _, params := range []string{"packetization-mode=2", "packetization-mode=1;sprop-parameter-sets=/", "packetization-mode=1;profile-level-id=ff001f"} {
		m, e := s.negotiateSDP([]byte(strings.Replace(offer, "packetization-mode=1;profile-level-id=64001f", params, 1)), true)
		check(t, e)
		if m.video != nil {
			t.Fatal("unsupported profile", params)
		}
		m.close()
	}
}

func TestSIPVideo(t *testing.T) {
	ffmpeg := os.Getenv("TAYGA_TEST_FFMPEG")
	if ffmpeg == "" {
		t.Skip("requires FFmpeg with AVC, HEVC and VP8")
	}
	for _, tc := range []struct {
		codec, profile, params string
		stage                  int
	}{
		{avcCodec, "baseline", "packetization-mode=1;profile-level-id=42e01f", 6},
		{avcCodec, "high", "packetization-mode=1;profile-level-id=64001f", 6},
		{hevcCodec, "main", "profile-id=1;level-id=93", 25},
	} {
		t.Run(tc.codec+"/"+tc.profile, func(t *testing.T) {
			stage, codec := tc.stage, tc.codec
			f := makeVideoFixture(t, stage, false, ffmpeg)
			local, cam, _ := testVideoSource(t, f, ffmpeg, stage)
			red, white := videoFrame(t, ffmpeg, vp8Codec, "red"), videoFrame(t, ffmpeg, vp8Codec, "white")
			yellow := profiledFrame(t, ffmpeg, codec, "yellow", tc.profile)
			var pay rtp.Payloader = &codecs.H264Payloader{}
			params := tc.params
			if codec == hevcCodec {
				pay = &codecs.H265Payloader{}
			} else {
				checkAVCProfile(t, yellow, tc.profile)
			}
			viewer := &phone{sip: f.peer, audio: loopback(t), video: loopback(t), target: f.gw.LocalAddr(), extension: "7001", id: uuid.NewString(), pt: 8}
			slides := loopback(t)
			port := func(c *net.UDPConn) int { return c.LocalAddr().(*net.UDPAddr).Port }
			offer := fmt.Sprintf("%sm=audio %d RTP/AVP 8\r\nm=video %d RTP/AVP 96\r\na=rtpmap:96 %s\r\na=fmtp:96 %s\r\nm=video %d RTP/AVP 97\r\na=rtpmap:97 %s\r\na=fmtp:97 %s\r\na=label:32\r\na=content:slides\r\na=recvonly\r\nm=application 9 TCP/BFCP *\r\na=setup:active\r\na=connection:new\r\na=floorctrl:c-only\r\na=bfcpver:1\r\n", sipOffer, port(viewer.audio), port(viewer.video), codec, params, port(slides), codec, params)
			res := viewer.requestSDP(t, "INVITE", 200, offer)
			viewer.to = res.To().Value()
			var answer sdp.SessionDescription
			check(t, answer.Unmarshal(res.Body()))
			if len(answer.MediaDescriptions) != 4 {
				t.Fatal("SDP length")
			}
			for _, md := range answer.MediaDescriptions {
				if md.MediaName.Port.Value < 1024 {
					t.Fatal("rejected stream", md.MediaName)
				}
			}
			viewer.request(t, "ACK", 0)
			floor := answer.MediaDescriptions[3]
			attr := func(name string) uint64 {
				v, _ := floor.Attribute(name)
				x, e := strconv.ParseUint(v, 10, 32)
				check(t, e)
				return x
			}
			mapping, _ := floor.Attribute("floorid")
			if mapping != "1 mstrm:32" {
				t.Fatal("BFCP mstrm mapping")
			}
			bfcp := &floorServer{conference: uint32(attr("confid")), user: uint16(attr("userid"))}
			c, e := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", floor.MediaName.Port.Value), time.Second)
			check(t, e)
			defer c.Close()
			check(t, c.SetDeadline(time.Now().Add(10*time.Second)))
			_, e = c.Write(bfcp.packet(hello, 1))
			check(t, e)
			ack, e := readFloorPacket(c)
			check(t, e)
			if ack[1] != helloAck || binary.BigEndian.Uint16(ack[8:]) != 1 {
				t.Fatal("missing HelloAck")
			}
			_, e = c.Write(bfcp.packet(floorQuery, 2, floorAttr(2, 0, 1)))
			check(t, e)
			status, e := readFloorPacket(c)
			check(t, e)
			if status[1] != floorStatus || !bytes.Contains(status, floorAttr(5, 3, 0)) {
				t.Fatal("missing floor grant", status)
			}
			t.Log("BFCP HelloAck and FloorStatus granted for presentation label 32")
			dst := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: answer.MediaDescriptions[1].MediaName.Port.Value}
			tick := time.NewTicker(time.Second / 15)
			defer tick.Stop()
			var seq uint16
			for n := uint16(1); n <= 60; n++ {
				<-tick.C
				sendToSFU(t, local.camera, n, red)
				sendToSFU(t, local.screen, n, white)
				fragments := pay.Payload(500, yellow)
				for j, b := range fragments {
					seq++
					packet := rtp.Packet{Header: rtp.Header{Version: 2, SSRC: 222, PayloadType: 96, Marker: j == len(fragments)-1, SequenceNumber: seq, Timestamp: uint32(n) * 6000}, Payload: b}
					raw, e := packet.Marshal()
					check(t, e)
					_, e = viewer.video.WriteToUDP(raw, dst)
					check(t, e)
				}
			}
			verifyVideo(t, viewer.video, ffmpeg, codec, 96, red, 81, tc.profile)
			verifyVideo(t, slides, ffmpeg, codec, 97, white, 235, tc.profile)
			verifyVideo(t, cam, ffmpeg, vp8Codec, 96, red, 210, "")
			_, e = f.svc.State(t.Context(), f.guest, f.id, local.admission.Session, meetings.MediaState{Mic: true, Camera: true})
			check(t, e)
			closed, e := readFloorPacket(c)
			check(t, e)
			if closed[1] != floorStatus || len(closed) != 16 || binary.BigEndian.Uint16(closed[8:]) != 0 {
				t.Fatal("floor status not cleared", closed)
			}
			viewer.request(t, "BYE", 200)
		})
	}
}

func TestBFCPAdmission(t *testing.T) {
	s := Server{listen: netip.MustParseAddrPort("127.0.0.1:5068"), peer: netip.MustParseAddrPort("127.0.0.1:5070")}
	rx := loopback(t)
	offer := fmt.Sprintf("%sm=audio 23000 RTP/AVP 0\r\nm=application 9 TCP/BFCP *\r\na=setup:actpass\r\na=floorctrl:c-only\r\na=bfcpver:1\r\nm=video %d RTP/AVP 121\r\na=rtpmap:121 VP8/90000\r\na=content:slides\r\na=label:32\r\na=recvonly\r\n", sipOffer, rx.LocalAddr().(*net.UDPAddr).Port)
	for _, pair := range [][2]string{{"actpass", "passive"}, {"TCP/BFCP", "UDP/BFCP"}, {"bfcpver:1", "bfcpver:2"}, {"c-only", "s-only"}, {"label:32", "label:bad"}} {
		if trunk, e := s.negotiateSDP([]byte(strings.Replace(offer, pair[0], pair[1], 1)), true); e == nil {
			trunk.close()
			t.Fatal("invalid floor negotiation", pair)
		}
	}
	trunk, err := s.negotiateSDP([]byte(offer), true)
	check(t, err)
	defer trunk.close()
	f := trunk.floor
	if f == nil || trunk.video != nil || trunk.slides == nil || trunk.slides.receive || !trunk.slides.send {
		t.Fatal("bad presentation negotiation")
	}
	cxt, cancel := context.WithCancel(t.Context())
	defer cancel()
	go f.serve(cxt)
	m := meeting{trunk: trunk}
	m.active.Store(true)
	m.slides.selectSlot(2)
	f.update(true)
	video := func(want bool) {
		t.Helper()
		p := rtp.Packet{Header: rtp.Header{Version: 2, Marker: true}, Payload: []byte{0x10, 0x01}}
		check(t, m.sendVideo(trunk.slides, &p))
		check(t, rx.SetReadDeadline(time.Now().Add(150*time.Millisecond)))
		var data [256]byte
		_, _, err := rx.ReadFromUDP(data[:])
		if want {
			check(t, err)
		} else if !os.IsTimeout(err) {
			t.Fatal("unexpected presentation on closed floor", err)
		}
	}
	dial := func() net.Conn {
		t.Helper()
		c, e := net.DialTimeout("tcp4", f.listener.Addr().String(), time.Second)
		check(t, e)
		check(t, c.SetDeadline(time.Now().Add(4*time.Second)))
		return c
	}
	// A mismatched user and a client skipping Hello cannot see the screen.
	badUser := f.packet(hello, 1)
	badUser[11] ^= 1
	for _, pkt := range [][]byte{badUser, f.packet(floorQuery, 1, floorAttr(2, 0, 1)), f.packet(hello, 0)} {
		c := dial()
		_, err = c.Write(pkt)
		check(t, err)
		if _, e := readFloorPacket(c); e == nil || os.IsTimeout(e) {
			t.Fatal("BFCP invalid session not closed", e)
		}
		c.Close()
		video(false)
	}
	c := dial()
	defer c.Close()
	exchange := func(msg []byte, kind byte) []byte {
		t.Helper()
		_, e := c.Write(msg)
		check(t, e)
		resp, e := readFloorPacket(c)
		check(t, e)
		if resp[0] != 0x20 || resp[1] != kind || !bytes.Equal(resp[4:12], msg[4:12]) {
			t.Fatal("invalid transaction response", resp)
		}
		return resp[12:]
	}
	exchange(f.packet(11, 1), 12)
	if b := exchange(f.packet(7, 2, []byte{4, 4, 0, 2}), 13); !bytes.Equal(b, []byte{12, 3, 6, 0}) {
		t.Fatal("invalid floor accepted", b)
	}
	if b := exchange(f.packet(7, 3, []byte{43, 4, 0, 1}), 13); !bytes.Equal(b, []byte{12, 4, 4, 42}) {
		t.Fatal("unknown mandatory attribute", b)
	}
	if b := exchange(f.packet(1, 4, []byte{4, 4, 0, 1}), 4); !bytes.Contains(b, []byte{10, 4, 4, 0}) {
		t.Fatal("client took room floor", b)
	}
	if b := exchange(f.packet(7, 5, []byte{4, 4, 0, 1}), 8); !bytes.Contains(b, []byte{10, 4, 3, 0}) {
		t.Fatal("missing screen", b)
	}
	video(true)
	f.update(false)
	idle, e := readFloorPacket(c)
	check(t, e)
	if !bytes.Equal(idle, f.packet(8, 0, []byte{4, 4, 0, 1})) {
		t.Fatal("did not release floor", idle)
	}
	exchange(f.packet(16, 6), 17)
	if _, e = readFloorPacket(c); e == nil || os.IsTimeout(e) {
		t.Fatal("BFCP connection left open", e)
	}
	video(false)
}

func TestVideoAccessUnits(t *testing.T) {
	v := newVideoEncoder("", vp8Codec, avcCodec, "baseline", nil)
	p := rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: 1, SSRC: 11, Timestamp: 1}, Payload: []byte{0x10, 1}}
	v.push(&p)
	p.SequenceNumber = 3
	p.Payload = []byte{0, 2}
	p.Marker = true
	v.push(&p)
	p.Timestamp++
	p.SequenceNumber++
	v.push(&p)
	if len(v.queue) != 0 {
		t.Fatal("incomplete frame delivered")
	}
	p.Payload = []byte{0x10, 3}
	for range cap(v.queue) + 2 {
		p.SequenceNumber++
		p.Timestamp++
		v.push(&p)
	}
	if len(v.queue) != cap(v.queue) {
		t.Fatal("queue is not bounded")
	}
	p.Payload[1] = 0
	if frame := <-v.queue; !bytes.Equal(frame.payload, []byte{3}) {
		t.Fatal("retained caller's buffer")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := v.run(ctx, nil); err != context.DeadlineExceeded {
		t.Fatal("attempt to start FFmpeg without keyframe", err)
	}
}
