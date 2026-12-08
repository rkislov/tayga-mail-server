package mediaserver

import (
	"context"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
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
					Payload: []byte{0x10, byte(i + 1)},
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
	var settings webrtc.SettingEngine
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	settings.SetIncludeLoopbackCandidate(true)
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
	if slot >= 0 {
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
	mediaSlots := stageSize
	if mediaSlots == 0 {
		mediaSlots = meetingmedia.WebinarStageSize
	}
	for remote := range mediaSlots {
		if remote == slot {
			continue
		}
		for _, kind := range mediaKinds {
			if _, err := pc.AddTransceiverFromKind(kind, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
				t.Fatal(err)
			}
		}
	}
	received := make(chan meetingPacket, mediaSlots*mediaCount)
	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		packet, _, err := track.ReadRTP()
		if err == nil && len(packet.Payload) == 2 {
			received <- meetingPacket{track.ID(), packet.Payload[1]}
		}
	})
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
	answer, err := server.connect(ctx, room, uuid.NewString(), meetingmedia.Offer{Slot: slot, StageSize: stageSize, Upstream: upstream, SDP: pc.LocalDescription().SDP})
	if err != nil {
		t.Fatal(err)
	}
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	return tracks, pc, received
}
