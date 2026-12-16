// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pion/ice/v4"
	opuscodec "github.com/pion/opus"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/meetingmedia"
	vp8decoder "golang.org/x/image/vp8"
)

// Independent WebRTC publishers occupy every fifth stage slot, so a lane,
// a stage slot and the source's sequence of frames cannot be confused.
// Small keyframes at 5 Hz test source selection, not production bitrate.
func TestMeetingVideoWindowsPilot(t *testing.T) {
	if os.Getenv("TAYGA_MEETING_WINDOWS_PILOT") != "1" {
		t.Skip("set TAYGA_MEETING_WINDOWS_PILOT=1 for 102 loopback WebRTC clients")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	const token = "local-only-video-windows-test-token"
	node, err := Start(ctx, Options{Listen: "127.0.0.1:0", Token: token, Capacity: meetingmedia.MaxStageSize})
	if err != nil {
		t.Fatal(err)
	}
	defer node.Close()
	server := httptest.NewTLSServer(node)
	defer server.Close()
	var settings webrtc.SettingEngine
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	api, err := mediaAPI(settings)
	if err != nil {
		t.Fatal(err)
	}
	w := &windowPilot{
		api: api, room: uuid.NewString(), incoming: make(chan windowRTP, 2048),
		client: meetingmedia.Client{Origin: server.URL, HTTP: server.Client(), Token: token, Generation: 1, Incarnation: uuid.NewString()},
	}
	defer func() {
		for _, pc := range w.connections {
			_ = pc.GracefulClose()
		}
	}()

	for i := range w.sources {
		w.sources[i] = w.connect(t, ctx, uuid.NewString(), i*5, 6)
	}
	for i, windows := range []int{50, 100} {
		w.viewers[i] = w.connect(t, ctx, uuid.NewString(), 498+i, windows)
	}
	w.verify(t, ctx, "initial", [2]int{0, 0})
	w.offPageAudio(t, ctx)
	w.verify(t, ctx, "switched", [2]int{50, 51})

	// Keep all 100 publishers live. Reuse each receiver's session ID and
	// stage slot, negotiate a fresh transport and restore the second page.
	for i, old := range w.viewers {
		if err := w.client.Call(ctx, http.MethodDelete, w.room+"/peers/"+old.id, nil, nil); err != nil {
			t.Fatal(err)
		}
		_ = old.pc.GracefulClose()
		w.viewers[i] = w.connect(t, ctx, old.id, old.slot, old.windows)
	}
	w.verify(t, ctx, "reconnected", [2]int{50, 51})
}

type windowPilot struct {
	api         *webrtc.API
	client      meetingmedia.Client
	room        string
	connections []*webrtc.PeerConnection
	sources     [100]*windowPeer
	viewers     [2]*windowPeer
	incoming    chan windowRTP
	seq         uint16
}

type windowPeer struct {
	id            string
	slot, windows int
	pc            *webrtc.PeerConnection
	tracks        [mediaCount]*webrtc.TrackLocalStaticRTP
}

type windowTrack struct {
	slot int
	id   string
}

type windowRTP struct {
	key    windowTrack
	codec  string
	packet *rtp.Packet
}

func (w *windowPilot) connect(t *testing.T, ctx context.Context, id string, slot, windows int) *windowPeer {
	t.Helper()
	pc, err := w.api.NewPeerConnection(webrtc.Configuration{BundlePolicy: webrtc.BundlePolicyMaxBundle})
	if err != nil {
		t.Fatal(err)
	}
	w.connections = append(w.connections, pc)
	p := &windowPeer{id: id, slot: slot, windows: windows, pc: pc}
	for medium, codec := range []webrtc.RTPCodecCapability{opus, vp8, vp8} {
		track, err := webrtc.NewTrackLocalStaticRTP(codec, trackNames[medium], "source")
		if err != nil {
			t.Fatal(err)
		}
		p.tracks[medium] = track
		if _, err := pc.AddTransceiverFromTrack(track, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range windows + 2 {
		kind := webrtc.RTPCodecTypeVideo
		if i == 0 {
			kind = webrtc.RTPCodecTypeAudio
		}
		if _, err := pc.AddTransceiverFromKind(kind, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
			t.Fatal(err)
		}
	}
	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		key := windowTrack{slot, track.ID()}
		for {
			pkt, _, err := track.ReadRTP()
			if err != nil {
				return
			}
			if windows == 6 {
				continue // drain the audio mix on camera publishers
			}
			select {
			case w.incoming <- windowRTP{key, track.Codec().MimeType, pkt}:
			case <-ctx.Done():
				return
			}
		}
	})
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	ready := webrtc.GatheringCompletePromise(pc)
	if err = pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-ready:
	}
	answer, err := w.client.Connect(ctx, w.room, id, meetingmedia.Offer{
		SDP: pc.LocalDescription().SDP, Slot: slot, StageSize: meetingmedia.MaxStageSize, VideoWindows: windows,
	})
	if err != nil {
		t.Fatalf("slot %d offer for %d windows: %v", slot, windows, err)
	}
	if err = pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	if len(pc.GetTransceivers()) != windows+5 {
		t.Fatalf("slot %d negotiated %d transceivers, want %d", slot, len(pc.GetTransceivers()), windows+5)
	}
	return p
}

// Two genuine one-packet VP8 keyframes made from 16x16 YUV420p grey tiles
// (Y=100 and 185, U=V=128) with libwebp. The brighter tile is screen share.
const windowCamera = "\x30\x01\x00\x9d\x01\x2a\x10\x00\x10\x00\x02\x40\x38\x25\xa4\x00\x03\x70\x00\xfe\xec\xb4\x00\x00"
const windowScreen = "\x30\x01\x00\x9d\x01\x2a\x10\x00\x10\x00\x02\x40\x38\x25\xa4\x00\x03\x70\x00\xfe\xf2\xc2\x00\x00"

func (w *windowPilot) publish(t *testing.T) {
	t.Helper()
	w.seq++
	for source, p := range w.sources {
		for i, frame := range [...]string{windowCamera, windowScreen} {
			// RFC 7741: X,S,I set and a 15-bit PictureID. The high seven
			// bits identify the publisher, the low byte increases per frame.
			payload := append([]byte{0x90, 0x80, 0x80 | byte(source), byte(w.seq)}, frame...)
			if err := p.tracks[cameraMedia+i].WriteRTP(&rtp.Packet{
				Header:  rtp.Header{Version: 2, SequenceNumber: w.seq, Timestamp: uint32(w.seq) * 18000, Marker: true},
				Payload: payload,
			}); err != nil {
				t.Fatalf("source %d: %v", source, err)
			}
		}
	}
}

func (w *windowPilot) verify(t *testing.T, ctx context.Context, phase string, start [2]int) {
	t.Helper()
	type target struct {
		source int
		frame  string
	}
	expected := make(map[windowTrack]target)
	for i, p := range w.viewers {
		slots := make([]int, p.windows)
		for lane := range slots {
			source := (start[i] + lane) % len(w.sources)
			slots[lane] = w.sources[source].slot
			expected[windowTrack{p.slot, fmt.Sprintf("slot-%d-camera", lane)}] = target{source, windowCamera}
		}
		expected[windowTrack{p.slot, "slot-0-screen"}] = target{start[i], windowScreen}
		if _, err := w.client.Refresh(ctx, w.room, p.id, meetingmedia.Subscriptions{Slots: slots}); err != nil {
			t.Fatalf("%s: slot %d, subscribe: %v", phase, p.slot, err)
		}
	}
	// Require two distinct new frames on every lane. Late packets from the
	// previous page never count, even if a lane kept the same source.
	floor := w.seq
	seen := make(map[windowTrack]uint16)
	done := make(map[windowTrack]bool)
	deadline, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for len(done) < len(expected) {
		select {
		case <-deadline.Done():
			for key, target := range expected {
				if !done[key] {
					t.Fatalf("%s: %d/%d complete, missing %v from source %d", phase, len(done), len(expected), key, target.source)
				}
			}
		case <-tick.C:
			w.publish(t)
		case msg := <-w.incoming:
			if msg.key.id == "slot-0-audio" {
				continue
			}
			want, ok := expected[msg.key]
			if !ok || msg.codec != webrtc.MimeTypeVP8 || !msg.packet.Marker {
				t.Fatalf("%s: unexpected video %+v, codec %s", phase, msg.key, msg.codec)
			}
			var descriptor codecs.VP8Packet
			frame, err := descriptor.Unmarshal(msg.packet.Payload)
			if err != nil || descriptor.I != 1 || descriptor.S != 1 {
				t.Fatalf("%s: bad VP8 descriptor: %v", phase, err)
			}
			seq := descriptor.PictureID & 255
			if seq <= floor {
				continue
			}
			if int(descriptor.PictureID>>8) != want.source || string(frame) != want.frame {
				t.Fatalf("%s: %v got publisher %d, want %d, frame match %t", phase, msg.key, descriptor.PictureID>>8, want.source, string(frame) == want.frame)
			}
			dec := vp8decoder.NewDecoder()
			dec.Init(bytes.NewReader(frame), len(frame))
			header, err := dec.DecodeFrameHeader()
			if err != nil || !header.KeyFrame || header.Width != 16 || header.Height != 16 {
				t.Fatalf("%s: invalid VP8 header: %v", phase, err)
			}
			if _, err := dec.DecodeFrame(); err != nil {
				t.Fatalf("%s: VP8 decode: %v", phase, err)
			}
			if seen[msg.key] != 0 && seen[msg.key] != seq {
				done[msg.key] = true
			}
			seen[msg.key] = seq
		}
	}
	health, err := w.client.Health(ctx)
	if err != nil || !health.Ready || health.Rooms != 1 || health.Peers != len(w.sources)+len(w.viewers) {
		t.Fatalf("%s: SFU after delivery: %+v, %v", phase, health, err)
	}
	for _, peer := range append(w.sources[:], w.viewers[:]...) {
		if state := peer.pc.ConnectionState(); state != webrtc.PeerConnectionStateConnected {
			t.Fatalf("%s: slot %d is %s after delivery", phase, peer.slot, state)
		}
	}
	t.Logf("%s: %d WebRTC peers, simultaneous 50+100 camera lanes and 2 screens, >=%d decoded VP8 frames with correct source and lane", phase, health.Peers, 2*len(done))
}

func (w *windowPilot) offPageAudio(t *testing.T, ctx context.Context) {
	t.Helper()
	enc, err := opuscodec.NewEncoder(opuscodec.WithSampleRate(48000), opuscodec.WithChannels(1), opuscodec.WithBitrate(32000), opuscodec.WithApplication(opuscodec.ApplicationVoIP))
	if err != nil {
		t.Fatal(err)
	}
	dec, err := opuscodec.NewDecoderWithOutput(48000, 1)
	if err != nil {
		t.Fatal(err)
	}
	talker, listener := w.sources[99], w.viewers[0]
	pcm := make([]byte, 1920)
	wire := make([]byte, 1500)
	received := make([]int16, 5760)
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	peak, frames, audible := 0, 0, 0
	active := false
	for frames < 50 {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-tick.C:
			for i := range 960 {
				value := int16(6000 * math.Sin(2*math.Pi*440*float64(frames*960+i)/48000))
				binary.LittleEndian.PutUint16(pcm[2*i:], uint16(value))
			}
			n, err := enc.Encode(pcm, wire)
			if err != nil {
				t.Fatal(err)
			}
			frames++
			if err := talker.tracks[audioMedia].WriteRTP(&rtp.Packet{
				Header:  rtp.Header{Version: 2, SequenceNumber: uint16(frames), Timestamp: uint32(frames * 960), Marker: frames == 1},
				Payload: wire[:n],
			}); err != nil {
				t.Fatal(err)
			}
			if frames%10 == 0 && !active {
				id, err := w.client.Refresh(ctx, w.room, listener.id, nil)
				if err != nil {
					t.Fatal(err)
				}
				active = id == talker.id
			}
		case msg := <-w.incoming:
			if msg.key != (windowTrack{listener.slot, "slot-0-audio"}) {
				continue
			}
			if msg.codec != webrtc.MimeTypeOpus {
				t.Fatalf("unexpected mix codec %s", msg.codec)
			}
			n, err := dec.DecodeToInt16(msg.packet.Payload, received)
			if err != nil {
				t.Fatal(err)
			}
			framePeak := 0
			for _, sample := range received[:n] {
				framePeak = max(framePeak, int(sample), -int(sample))
			}
			if framePeak > 300 {
				audible++
				peak = max(peak, framePeak)
			}
		}
	}
	if !active || audible < 5 {
		t.Fatalf("off-page talker: speaker confirmed=%t audible frames=%d decoded peak=%d", active, audible, peak)
	}
	t.Logf("off-page slot %d identified via active-speaker header and heard on 50-camera page (%d audible Opus frames, peak=%d)", talker.slot, audible, peak)
}
