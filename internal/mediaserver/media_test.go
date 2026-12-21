package mediaserver

import (
	"bytes"
	"context"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pion/ice/v4"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/meetingmedia"
)

func TestForwardsSeparateMeetingTracks(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const token = "test-token-with-at-least-thirty-two-characters"
	probe := httptest.NewTLSServer(http.NotFoundHandler())
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: probe.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	probe.Close()
	start := func() (*Node, *httptest.Server) {
		node, err := Start(ctx, Options{Listen: "127.0.0.1:0", Token: token, Capacity: 12, CAFile: ca})
		if err != nil {
			t.Fatal(err)
		}
		httpServer := httptest.NewTLSServer(node)
		t.Cleanup(func() { node.Close(); httpServer.Close() })
		return node, httpServer
	}
	stage, stageAPI := start()
	edge, _ := start()
	room := uuid.NewString()
	tracks, source, _ := connectMeetingPeer(t, ctx, stage, room, 0, 0, "")
	_, sink, received := connectMeetingPeer(t, ctx, edge, room, -1, 0, stageAPI.URL)
	expectMeetingTracks(t, ctx, tracks, received, 0, source, sink)
}

func TestTwentyParticipantMeeting(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	node, err := Start(ctx, Options{Listen: "127.0.0.1:0", Token: "test-token-with-at-least-thirty-two-characters", Capacity: 20})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(node.Close)
	room := uuid.NewString()
	_, first, received := connectMeetingPeer(t, ctx, node, room, 0, 20, "")
	for slot := 1; slot < 19; slot++ {
		connectMeetingPeer(t, ctx, node, room, slot, 20, "")
	}
	tracks, last, _ := connectMeetingPeer(t, ctx, node, room, 19, 20, "")
	expectMeetingTracks(t, ctx, tracks, received, 19, last, first)
}

func TestMediaNodeClosesInactiveRoom(t *testing.T) {
	node, err := Start(t.Context(), Options{Listen: "127.0.0.1:0", Token: "test-token-with-at-least-thirty-two-characters", Capacity: 20})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(node.Close)
	id := uuid.NewString()
	connectMeetingPeer(t, t.Context(), node, id, 0, 20, "")
	node.mu.Lock()
	room := node.rooms[id]
	now := time.Now()
	for _, peer := range room.peers {
		peer.expires = now.Add(peerLease)
	}
	node.mu.Unlock()
	node.reap(now.Add(peerLease-time.Second), false)
	node.mu.Lock()
	count := len(room.peers)
	node.mu.Unlock()
	if count != 1 {
		t.Fatalf("active peers: %d", count)
	}
	node.reap(now.Add(peerLease), false)
	node.mu.Lock()
	count = len(room.peers)
	node.mu.Unlock()
	if count != 0 {
		t.Fatalf("inactive peer retained: %d", count)
	}
	node.reap(now.Add(2*peerLease), false)
	node.mu.Lock()
	_, exists := node.rooms[id]
	node.mu.Unlock()
	if exists || room.ctx.Err() == nil {
		t.Fatal("idle room survived or its media context was not cancelled")
	}
}

func expectMeetingTracks(t *testing.T, ctx context.Context, tracks [mediaCount]*webrtc.TrackLocalStaticRTP, received <-chan meetingPacket, slot int, source, sink *webrtc.PeerConnection) {
	t.Helper()
	ticker := time.NewTicker(30 * time.Millisecond)
	defer ticker.Stop()
	pending := make(map[string]byte, mediaCount)
	for i, medium := range trackNames {
		pending[fmt.Sprintf("slot-%d-%s", slot, medium)] = byte(i + 1)
	}
	// A VP8 interframe without a preceding keyframe cannot start a
	// subscription. Verify actual, distinct keyframes across both hops.
	payloads := [mediaCount][]byte{audioMedia: {0xf8, 0xff, 0xfe}, cameraMedia: append([]byte{0x10}, windowCamera...), screenMedia: append([]byte{0x10}, windowScreen...)}
	var sequence uint16
	for len(pending) > 0 {
		select {
		case <-ctx.Done():
			t.Fatalf("tracks were not forwarded: %v (publisher %v, subscriber %v)", pending, source.ConnectionState(), sink.ConnectionState())
		case <-ticker.C:
			sequence++
			for i, track := range tracks {
				err := track.WriteRTP(&rtp.Packet{
					Header:  rtp.Header{Version: 2, SequenceNumber: sequence, Timestamp: uint32(sequence) * 3000, Marker: true},
					Payload: payloads[i],
				})
				if err != nil {
					t.Fatal(err)
				}
			}
		case packet := <-received:
			if expected, ok := pending[packet.id]; ok {
				if expected != packet.marker {
					t.Fatalf("wrong media in %s: got %d, want %d", packet.id, packet.marker, expected)
				}
				delete(pending, packet.id)
			}
		}
	}
}

type meetingPacket struct {
	id     string
	marker byte
}

func connectMeetingPeer(t *testing.T, ctx context.Context, server *Node, room string, slot, stageSize int, upstream string) ([mediaCount]*webrtc.TrackLocalStaticRTP, *webrtc.PeerConnection, <-chan meetingPacket) {
	t.Helper()
	received := make(chan meetingPacket, max(stageSize, meetingmedia.WebinarStageSize)*mediaCount)
	tracks, pc := connectMeetingTracks(t, ctx, server, room, uuid.NewString(), slot, stageSize, upstream, func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		packet, _, err := track.ReadRTP()
		if err == nil {
			var marker byte
			switch {
			case string(packet.Payload) == "\xf8\xff\xfe":
				marker = audioMedia + 1
			case bytes.HasSuffix(packet.Payload, []byte(windowCamera)):
				marker = cameraMedia + 1
			case bytes.HasSuffix(packet.Payload, []byte(windowScreen)):
				marker = screenMedia + 1
			}
			received <- meetingPacket{track.ID(), marker}
		}
	})
	return tracks, pc, received
}

func connectMeetingTracks(t *testing.T, ctx context.Context, server *Node, room, id string, slot, stageSize int, upstream string, receive func(*webrtc.TrackRemote, *webrtc.RTPReceiver)) ([mediaCount]*webrtc.TrackLocalStaticRTP, *webrtc.PeerConnection) {
	t.Helper()
	return connectMeetingLayout(t, ctx, server, room, id, meetingmedia.Offer{Slot: slot, StageSize: stageSize, Upstream: upstream}, receive)
}

func connectMeetingLayout(t *testing.T, ctx context.Context, server *Node, room, id string, request meetingmedia.Offer, receive func(*webrtc.TrackRemote, *webrtc.RTPReceiver), prepare ...func(*webrtc.PeerConnection)) ([mediaCount]*webrtc.TrackLocalStaticRTP, *webrtc.PeerConnection) {
	t.Helper()
	var settings webrtc.SettingEngine
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	client, err := mediaAPI(settings)
	if err != nil {
		t.Fatal(err)
	}
	pc, err := client.NewPeerConnection(webrtc.Configuration{BundlePolicy: webrtc.BundlePolicyMaxBundle})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	var tracks [mediaCount]*webrtc.TrackLocalStaticRTP
	if request.Slot >= 0 {
		for i := range mediaCount {
			codec := vp8
			if i == audioMedia {
				codec = opus
			}
			tracks[i], err = webrtc.NewTrackLocalStaticRTP(codec, fmt.Sprint(i), "test")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pc.AddTransceiverFromTrack(tracks[i], webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly}); err != nil {
				t.Fatal(err)
			}
		}
	}
	mediaSlots := request.StageSize
	if mediaSlots == 0 {
		mediaSlots = meetingmedia.WebinarStageSize
	}
	receiveKinds := make([]webrtc.RTPCodecType, 0)
	if request.VideoWindows > 0 {
		receiveKinds = append(receiveKinds, webrtc.RTPCodecTypeAudio, webrtc.RTPCodecTypeVideo)
		for range request.VideoWindows {
			receiveKinds = append(receiveKinds, webrtc.RTPCodecTypeVideo)
		}
	} else {
		for range meetingmedia.ReceiveCount(mediaSlots, request.Slot) {
			receiveKinds = append(receiveKinds, mediaKinds[:]...)
		}
	}
	for _, kind := range receiveKinds {
		if _, err := pc.AddTransceiverFromKind(kind, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
			t.Fatal(err)
		}
	}
	if receive != nil {
		pc.OnTrack(receive)
	}
	for _, setup := range prepare {
		setup(pc)
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	ready := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-ready:
	}
	request.SDP = pc.LocalDescription().SDP
	answer, err := server.connect(ctx, room, id, request)
	if err != nil {
		t.Fatal(err)
	}
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	return tracks, pc
}
