// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pion/ice/v4"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/meetingmedia"
	vp8decoder "golang.org/x/image/vp8"
)

// All 50 clients publish and receive at the same time. The VP8 images
// themselves carry a six-frame binary pattern unique to each publisher.
// The small grey tiles at 5 Hz verify routing, not full-resolution bitrate.
func TestSymmetricMeetingPilot(t *testing.T) {
	if os.Getenv("TAYGA_MEETING_SYMMETRIC_PILOT") != "1" {
		t.Skip("set TAYGA_MEETING_SYMMETRIC_PILOT=1 for 50 simultaneous loopback publishers and receivers")
	}
	const (
		count    = 50
		pairs    = count * (count - 1)
		bits     = 6
		complete = (1 << bits) - 1
		token    = "local-symmetric-loopback-pilot-token"
	)
	started := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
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
		api: api, room: uuid.NewString(), incoming: make(chan windowRTP, 2*pairs),
		client: meetingmedia.Client{Origin: server.URL, HTTP: server.Client(), Token: token, Generation: 1, Incarnation: uuid.NewString()},
	}
	defer func() {
		cancel() // release callbacks even if the bounded packet queue is full
		for _, pc := range w.connections {
			_ = pc.GracefulClose()
		}
	}()
	memoryMiB := func() uint64 {
		t.Helper()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		used := (m.Sys - m.HeapReleased) >> 20
		if used > 1200 {
			t.Fatalf("stopping loopback at %d MiB Go memory", used)
		}
		return used
	}
	var peers [count]*windowPeer
	for slot := range peers {
		peers[slot] = w.connect(t, ctx, uuid.NewString(), slot, count)
		if (slot+1)%10 == 0 {
			t.Logf("negotiated %d/%d in %s, Go memory %d MiB", slot+1, count, time.Since(started).Round(time.Millisecond), memoryMiB())
		}
	}
	expected := make(map[windowTrack]int, pairs)
	for receiver, p := range peers {
		slots := make([]int, count-1)
		for lane := range slots {
			source := (receiver + lane + 1) % count
			slots[lane] = source
			expected[windowTrack{receiver, fmt.Sprintf("slot-%d-camera", lane)}] = source
		}
		if _, err := w.client.Refresh(ctx, w.room, p.id, meetingmedia.Subscriptions{Slots: slots}); err != nil {
			t.Fatalf("receiver %d: %v", receiver, err)
		}
	}
	t.Logf("%d simultaneous camera publishers, each subscribed to the other %d, %d distinct directed pairs", count, count-1, len(expected))

	// Spread each 200 ms round over ten batches. Keep every camera sending
	// until the entire six-bit pattern is decoded at all 49 destinations.
	const batch = 5
	tick := time.NewTicker(200 * time.Millisecond / (count / batch))
	defer tick.Stop()
	var seen [count][count]uint8
	next, verified, decoded := 0, 0, 0
	decoder := vp8decoder.NewDecoder()
	for verified < pairs {
		select {
		case <-ctx.Done():
			for key, source := range expected {
				if mask := seen[key.slot][source]; mask != complete {
					t.Fatalf("%d/%d pairs verified, %v from %d has mask %06b: %v", verified, pairs, key, source, mask, ctx.Err())
				}
			}
		case <-tick.C:
			if next == 0 {
				w.seq++
				if w.seq%5 == 0 {
					memoryMiB()
				}
			}
			for source := next; source < next+batch; source++ {
				frame := windowCamera
				if source&(1<<((w.seq-1)%bits)) != 0 {
					frame = windowScreen // brighter 16x16 tile, still on the camera
				}
				packet := &rtp.Packet{
					Header:  rtp.Header{Version: 2, SequenceNumber: w.seq, Timestamp: uint32(w.seq) * 18000, Marker: true},
					Payload: append([]byte{0x90, 0x80, 0x80 | byte(source), byte(w.seq)}, frame...),
				}
				if err := peers[source].tracks[cameraMedia].WriteRTP(packet); err != nil {
					t.Fatalf("source %d: %v", source, err)
				}
			}
			next = (next + batch) % count
		case msg := <-w.incoming:
			source, ok := expected[msg.key]
			if !ok || source == msg.key.slot || msg.codec != webrtc.MimeTypeVP8 || !msg.packet.Marker {
				t.Fatalf("unexpected track %v (%s)", msg.key, msg.codec)
			}
			var desc codecs.VP8Packet
			frame, err := desc.Unmarshal(msg.packet.Payload)
			seq := desc.PictureID & 255
			if err != nil || desc.I != 1 || desc.S != 1 || int(desc.PictureID>>8) != source || seq == 0 || seq > w.seq {
				t.Fatalf("%v: expected source %d, got picture ID %d: %v", msg.key, source, desc.PictureID, err)
			}
			decoder.Init(bytes.NewReader(frame), len(frame))
			header, err := decoder.DecodeFrameHeader()
			if err != nil || !header.KeyFrame || header.Width != 16 || header.Height != 16 {
				t.Fatalf("%v: invalid keyframe header: %v", msg.key, err)
			}
			img, err := decoder.DecodeFrame()
			if err != nil {
				t.Fatalf("%v: VP8 decode: %v", msg.key, err)
			}
			bit := uint8(1 << ((seq - 1) % bits))
			if bright := img.Y[img.YOffset(8, 8)] > 140; bright != (uint8(source)&bit != 0) {
				t.Fatalf("%v: decoded brightness does not match publisher %d at frame %d", msg.key, source, seq)
			}
			decoded++
			mask := &seen[msg.key.slot][source]
			if *mask != complete {
				*mask |= bit
				if *mask == complete {
					verified++
				}
			}
		}
	}
	health, err := w.client.Health(ctx)
	if err != nil || !health.Ready || health.Rooms != 1 || health.Peers != count {
		t.Fatalf("unexpected SFU health %+v, %v", health, err)
	}
	inventory, err := w.client.Inventory(ctx, w.room)
	if err != nil || len(inventory.Peers) != count {
		t.Fatalf("inventory peers: %d, %v", len(inventory.Peers), err)
	}
	for _, p := range inventory.Peers {
		if !p.Ready || p.Slot < 0 || p.Slot >= count || peers[p.Slot].id != p.ID || peers[p.Slot].pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
			t.Fatalf("missing or changed connection for slot %d", p.Slot)
		}
	}
	t.Logf("one SFU, %d connected clients, %d/%d pairs verified, %d decoded VP8 frames (16x16, 5 Hz), >=%d distinct frames per pair, %s elapsed, Go memory %d MiB", count, verified, pairs, decoded, bits, time.Since(started).Round(time.Millisecond), memoryMiB())
}
