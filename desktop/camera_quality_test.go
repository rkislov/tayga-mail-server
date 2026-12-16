package main

import (
	"image"
	"net"
	"testing"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/thesyncim/govpx"
)

func TestCameraQualityRTCP(t *testing.T) {
	// No devices, external candidates or ICE servers. Exercise the same
	// sender reader as the desktop with RTCP over actual SRTP transport.
	peer := func() *webrtc.PeerConnection {
		var config webrtc.SettingEngine
		config.SetIncludeLoopbackCandidate(true)
		config.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
		config.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
		p, err := webrtc.NewAPI(webrtc.WithSettingEngine(config)).NewPeerConnection(webrtc.Configuration{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = p.Close() })
		return p
	}
	tx, rx := peer(), peer()
	m := &conference{}
	m.camera.Store(true)
	track, err := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000}, "camera", "local")
	if err != nil {
		t.Fatal(err)
	}
	sender, err := tx.AddTrack(track)
	if err != nil {
		t.Fatal(err)
	}
	go m.drainFeedback(sender, true)
	transfer := func(a, b *webrtc.PeerConnection, sdp webrtc.SessionDescription, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		done := webrtc.GatheringCompletePromise(a)
		if err = a.SetLocalDescription(sdp); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			t.Fatal("ICE gathering")
		}
		if err = b.SetRemoteDescription(*a.LocalDescription()); err != nil {
			t.Fatal(err)
		}
	}
	offer, err := tx.CreateOffer(nil)
	transfer(tx, rx, offer, err)
	answer, err := rx.CreateAnswer(nil)
	transfer(rx, tx, answer, err)
	wait := func(check func() bool) {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for !check() {
			if time.Now().After(deadline) {
				t.Fatal("feedback timeout", m.cameraProfile())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	wait(func() bool {
		return tx.ConnectionState() == webrtc.PeerConnectionStateConnected && rx.ConnectionState() == webrtc.PeerConnectionStateConnected
	})
	var enc cameraEncoder
	defer enc.close()
	img := image.NewYCbCr(image.Rect(0, 0, 64, 48), image.YCbCrSubsampleRatio420)
	key, err := enc.packet(img, true)
	if err != nil {
		t.Fatal(err)
	}
	if err = track.WriteSample(media.Sample{Data: key, Duration: cameraPeriod}); err != nil {
		t.Fatal(err)
	}
	ssrc := uint32(sender.GetParameters().Encodings[0].SSRC)
	feedback := func(seq uint32, loss uint8) {
		block := rtcp.ReceptionReport{SSRC: ssrc, LastSequenceNumber: seq, FractionLost: loss}
		packet := &rtcp.ReceiverReport{SSRC: 11, Reports: []rtcp.ReceptionReport{block}}
		if err := rx.WriteRTCP([]rtcp.Packet{packet}); err != nil {
			t.Fatal(err)
		}
	}
	feedback(90000, 30)
	wait(func() bool { return m.quality.penalty.Load() == 1 })
	for i := range 4 {
		feedback(uint32(90001+i), 0)
	}
	wait(func() bool { return m.quality.penalty.Load() == 0 })
}

func TestCameraQualityReports(t *testing.T) {
	m := &conference{}
	var reports cameraReports
	observe := func(ssrc, last uint32, loss uint8, jitter uint32) {
		block := rtcp.ReceptionReport{SSRC: ssrc, LastSequenceNumber: last, FractionLost: loss, Jitter: jitter}
		reports.observe(&m.quality, 11, &rtcp.ReceiverReport{Reports: []rtcp.ReceptionReport{block}})
	}
	check := func(step int) {
		t.Helper()
		if got := m.cameraProfile(); got != cameraProfiles[step] {
			t.Fatalf("profile %v, want %d", got, step)
		}
	}
	observe(10, 99, 128, 10000)
	check(0)
	observe(11, 10, 24, 0)
	observe(11, 10, 24, 0)
	observe(11, 9, 24, 0)
	check(1)
	observe(11, 11, 0, 10000)
	check(2)
	m.setLayout(50)
	check(3)
	m.setDesign(newMeetingDesign(19))
	check(4)
	for seq := uint32(12); seq < 15; seq++ {
		observe(11, seq, 0, 0)
	}
	check(4)
	observe(11, 15, 0, 0)
	check(3)
	for seq := uint32(16); seq < 30; seq++ {
		observe(11, seq, 0, 0)
	}
	check(2)
	m.setLayout(0)
	check(0)
}
func TestCameraQualityVP8(t *testing.T) {
	src := image.NewYCbCr(image.Rect(0, 0, 640, 480), image.YCbCrSubsampleRatio420)
	for i := range src.Y {
		src.Y[i] = byte(i / 640)
	}
	for i := range src.Cb {
		src.Cb[i] = 80
		src.Cr[i] = 160
	}
	var enc cameraEncoder
	defer enc.close()
	dec, err := govpx.NewVP8Decoder(govpx.DecoderOptions{MaxWidth: 640, MaxHeight: 480})
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	start := time.Now()
	for _, step := range []int{0, 1, 2, 3, 4, 3, 2, 1, 0} {
		profile := cameraProfiles[step]
		frames := 0
		for i := range 15 {
			if !enc.due(start.Add(cameraPeriod*time.Duration(i)), profile.fps) {
				continue
			}
			frames++
			data, e := enc.encode(src, false, profile)
			if e != nil || len(data) == 0 || frames == 1 && data[0]&1 != 0 {
				t.Fatalf("step %d, packet %d, %v", step, len(data), e)
			}
			if e = dec.Decode(data); e != nil {
				t.Fatal(e)
			}
			frame, ok := dec.NextFrame()
			if !ok || frame.Width != profile.width || frame.Height != profile.width*3/4 || enc.target.BitrateKbps != profile.kbps || enc.target.FPS != profile.fps {
				t.Fatal("incorrect coded size or rate", step)
			}
		}
		if frames != profile.fps {
			t.Fatal("pacing", step, frames)
		}
		t.Logf("VP8 %dx%d, %d fps, target %d kbps", profile.width, profile.width*3/4, frames, profile.kbps)
		start = start.Add(time.Second)
	}
}
