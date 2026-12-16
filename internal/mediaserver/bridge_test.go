// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pion/ice/v4"
	codec "github.com/pion/opus"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/meetingmedia"
)

func TestBridgeMembership(t *testing.T) {
	n := generationNode(t)
	id, session := uuid.NewString(), uuid.NewString()
	for _, b := range []meetingmedia.Bridges{
		{StageSize: 20, BridgeOrigin: "https://stage.test"},
		{StageSize: 500, BridgeOrigin: "https://stage.test", Bridges: []string{"https://STAGE.test:443"}},
		{StageSize: 500, BridgeOrigin: "https://stage.test", Bridges: []string{"http://edge.test"}},
		{StageSize: 500, BridgeOrigin: "https://stage.test", Bridges: []string{"https://edge.test", "https://edge.test"}},
		{StageSize: 500, BridgeOrigin: "https://stage.test", Bridges: []string{"https://edge.test/path"}},
		{StageSize: 500, Bridges: []string{"https://edge.test"}},
	} {
		if validBridges(&b) {
			t.Fatalf("invalid bridge list accepted: %+v", b)
		}
	}
	req := httptest.NewRequest(http.MethodGet, meetingmedia.Path+id+"/bridge", nil)
	w := httptest.NewRecorder()
	n.ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatalf("unauthenticated bridge: %d", w.Code)
	}
	if got := n.testCommand("GET", id+"/bridge", commandGeneration{}, nil).Code; got != 404 || len(n.rooms) != 0 {
		t.Fatal("pull created an unassigned room")
	}
	req = httptest.NewRequest(http.MethodPut, meetingmedia.Path+id+"/peers/"+session, nil)
	req.Header.Set("Authorization", "Bearer "+n.token)
	req.Header.Set(meetingmedia.BridgesHeader, `{"stage_size":500,"bridge_origin":"http://invalid.test"}`)
	commandGeneration{2, uuid.New()}.acknowledge(req.Header)
	w = httptest.NewRecorder()
	n.ServeHTTP(w, req)
	if w.Code != 400 || len(n.generations) != 0 {
		t.Fatal("invalid bridge update advanced ownership")
	}
}

// Three independent Pion connections on three HTTPS SFUs in a full mesh.
// Each receives both remote cameras and just the first remote screen.
func TestBridgeMeetingLoopback(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	const token = "local-sfu-mesh-test-token-at-least-32"
	const size = 3
	slots := [size]int{499, 7, 301}
	var nodes [size]*Node
	var endpoints [size]*httptest.Server
	var clients [size]meetingmedia.Client
	boot := uuid.NewString()
	anchor := httptest.NewTLSServer(http.NotFoundHandler())
	ca := filepath.Join(t.TempDir(), "ca.pem")
	err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: anchor.Certificate().Raw}), 0600)
	anchor.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		for _, n := range nodes {
			if n != nil {
				n.Close()
			}
		}
		for _, s := range endpoints {
			if s != nil {
				s.Close()
			}
		}
	}()
	for i := range size {
		n, err := Start(ctx, Options{Listen: "127.0.0.1:0", Token: token, Capacity: 1, CAFile: ca})
		if err != nil {
			t.Fatal(err)
		}
		nodes[i] = n
		api := httptest.NewTLSServer(n)
		endpoints[i] = api
		clients[i] = meetingmedia.Client{Origin: api.URL, HTTP: api.Client(), Token: token, Generation: 2, Incarnation: boot}
	}
	var settings webrtc.SettingEngine
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	api, err := mediaAPI(settings)
	if err != nil {
		t.Fatal(err)
	}
	w := &windowPilot{api: api, room: uuid.NewString(), incoming: make(chan windowRTP, 1024)}
	defer func() {
		cancel()
		for _, pc := range w.connections {
			_ = pc.GracefulClose()
		}
	}()
	var peers [size]*windowPeer
	var rooms [size]*conference
	var decoders [size]codec.Decoder
	channels := [size]meetingmedia.AudioChannels{{Send: 1, Listen: 512}, {Send: 512, Listen: 1}, {Send: 0, Listen: 512}}
	for i, slot := range slots {
		w.client = clients[i]
		peers[i] = w.connect(t, ctx, uuid.NewString(), slot, 50)
		nodes[i].mu.Lock()
		rooms[i] = nodes[i].rooms[w.room]
		nodes[i].mu.Unlock()
		decoders[i], err = codec.NewDecoderWithOutput(48000, 1)
		if err != nil {
			t.Fatal(err)
		}
	}
	membership := func(i int, others ...int) *meetingmedia.Bridges {
		b := &meetingmedia.Bridges{StageSize: 500, BridgeOrigin: clients[i].Origin}
		for _, other := range others {
			b.Bridges = append(b.Bridges, clients[other].Origin)
		}
		return b
	}
	bind := func(i int, others ...int) {
		t.Helper()
		c := clients[i].WithAudio(&channels[i]).WithBridges(membership(i, others...))
		if _, err := c.Refresh(ctx, w.room, peers[i].id, meetingmedia.Subscriptions{Slots: []int{slots[(i+1)%size], slots[(i+2)%size]}}); err != nil {
			t.Fatalf("configure SFU %d: %v", i, err)
		}
	}
	for i := range size {
		bind(i, (i+1)%size, (i+2)%size)
	}
	stale := clients[0].WithBridges(membership(0))
	stale.Generation = 1
	if _, err := stale.Refresh(ctx, w.room, peers[0].id, nil); !errors.Is(err, meetingmedia.ErrGeneration) {
		t.Fatalf("stale bridge replacement: %v", err)
	}
	var sequence uint16
	tick := time.NewTicker(voicePeriod)
	defer tick.Stop()
	var enc [2]voiceEncoder
	var tones [2]voiceSum
	for i, hz := range []float64{500, 1300} {
		for j := range voiceSamples {
			tones[i][j] = int32(7000 * math.Sin(2*math.Pi*hz*float64(j)/48000))
		}
	}
	publish := func() {
		t.Helper()
		sequence++
		for i, p := range peers {
			for medium := range mediaCount {
				var payload []byte
				step := uint32(1800)
				if medium == audioMedia {
					if i == 2 {
						continue
					}
					payload = enc[i].encode(&tones[i], nil)
					step = voiceSamples
				} else {
					if sequence%3 != 0 {
						continue
					}
					frame := windowCamera
					if medium == screenMedia {
						frame = windowScreen
					}
					payload = append([]byte{0x90, 0x80, 0x80 | byte(i), byte(sequence)}, frame...)
				}
				if err := p.tracks[medium].WriteRTP(&rtp.Packet{
					Header: rtp.Header{Version: 2, Marker: true, SequenceNumber: sequence, Timestamp: uint32(sequence) * step}, Payload: payload,
				}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	var cameraSSRC uint32
	verify := func(phase string) {
		t.Helper()
		expected := map[windowTrack]int{}
		for i, slot := range slots {
			expected[windowTrack{slot, "slot-0-camera"}] = (i + 1) % size
			expected[windowTrack{slot, "slot-1-camera"}] = (i + 2) % size
			expected[windowTrack{slot, "slot-0-screen"}] = (i + 1) % size
		}
		var audio [size]int
		var speakers [size]bool
		start := sequence
		seen := map[windowTrack]bool{}
		for len(seen) != len(expected) || min(audio[0], audio[1], audio[2]) < 4 || !speakers[0] || !speakers[1] || !speakers[2] {
			select {
			case <-ctx.Done():
				t.Fatalf("%s: received %d/9 videos, audio %v, speaker %v", phase, len(seen), audio, speakers)
			case <-tick.C:
				publish()
				if sequence%5 == 0 {
					for i, source := range []int{1, 0, 1} {
						speaker, err := clients[i].Refresh(ctx, w.room, peers[i].id, nil)
						if err != nil {
							t.Fatal(err)
						}
						if speaker != "" && speaker != peers[source].id {
							t.Fatal("foreign speaker identity or channel")
						}
						speakers[i] = speaker == peers[source].id
					}
				}
			case msg := <-w.incoming:
				if msg.key.id == "slot-0-audio" {
					var pcm [voiceSamples * 6]int16
					for i, slot := range slots {
						if msg.key.slot != slot {
							continue
						}
						n, err := decoders[i].DecodeToInt16(msg.packet.Payload, pcm[:])
						if err != nil || n != voiceSamples {
							t.Fatalf("decode audio %d: %d %v", i, n, err)
						}
						want, other := toneAmplitude(pcm[:n], 1300), toneAmplitude(pcm[:n], 500)
						if i == 1 {
							want, other = other, want
						}
						if want > 800 && other < 200 {
							audio[i]++
						}
					}
					continue
				}
				want, ok := expected[msg.key]
				var desc codecs.VP8Packet
				frame, err := desc.Unmarshal(msg.packet.Payload)
				wantFrame := windowCamera
				if msg.key.id == "slot-0-screen" {
					wantFrame = windowScreen
				}
				if !ok || err != nil || int(desc.PictureID>>8) != want || string(frame) != wantFrame {
					t.Fatalf("%s: incorrect remote track %v from %d, want %d", phase, msg.key, desc.PictureID>>8, want)
				}
				if uint8(desc.PictureID-start) == 0 || uint8(desc.PictureID-start) > 127 {
					continue
				}
				seen[msg.key] = true
				if msg.key == (windowTrack{slots[2], "slot-0-camera"}) {
					cameraSSRC = msg.packet.SSRC
				}
			}
		}
		for i, c := range clients {
			inv, err := c.Inventory(ctx, w.room)
			if err != nil || len(inv.Peers) != 1 || inv.Peers[0].ID != peers[i].id || inv.Peers[0].Slot != slots[i] {
				t.Fatalf("SFU %d counted a relayed session: %+v %v", i, inv, err)
			}
		}
		t.Logf("%s: 3 SFUs, 6 remote cameras, 3 screens, Opus on channels 1 and 10, all speaker IDs confirmed", phase)
	}
	verify("initial")
	// Force feedback for slot 499 on node 2 and observe the actual source on node 0.
	published := rooms[0].routes.Load().stages[499].publishes[cameraMedia].Load()
	published.keyframeMu.Lock()
	published.lastKeyframe = time.Time{}
	published.keyframeMu.Unlock()
	for {
		select {
		case <-ctx.Done():
			t.Fatal("PLI did not reach the source")
		case <-tick.C:
			if err := peers[2].pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: cameraSSRC}}); err != nil {
				t.Fatal(err)
			}
		}
		published.keyframeMu.Lock()
		ok := !published.lastKeyframe.IsZero()
		published.keyframeMu.Unlock()
		if ok {
			break
		}
	}
	nodes[0].mu.Lock()
	old := rooms[0].bridge.outputs[clients[2].Origin]
	nodes[0].mu.Unlock()
	if old == nil {
		t.Fatal("missing established bridge")
	}
	old.stop()
	for {
		nodes[0].mu.Lock()
		now := rooms[0].bridge.outputs[clients[2].Origin]
		nodes[0].mu.Unlock()
		if now != nil && now != old {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("interrupted bridge did not reconnect")
		case <-tick.C:
		}
	}
	verify("stream reconnected")
	// Remove only link 0 <-> 2. Node 1 cannot relay either origin's packets.
	bind(0, 1)
	bind(2, 1)
	for range 8 {
		<-tick.C
		publish()
		if rooms[2].routes.Load().stages[499] != nil || rooms[0].routes.Load().stages[301] != nil {
			t.Fatal("de-listed bridge kept forwarding or formed a loop")
		}
	}
	bind(0, 1, 2)
	bind(2, 0, 1)
	verify("membership restored")
	if err := clients[0].Call(ctx, http.MethodDelete, fmt.Sprintf("%s/peers/%s", w.room, peers[0].id), nil, nil); err != nil {
		t.Fatal(err)
	}
	for rooms[1].routes.Load().stages[499] != nil || rooms[2].routes.Load().stages[499] != nil {
		select {
		case <-ctx.Done():
			t.Fatal("departed publisher still routed")
		case <-tick.C:
		}
	}
}
