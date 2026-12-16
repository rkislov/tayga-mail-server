// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/meetingmedia"
)

func TestVideoWindowAudioIsolation(t *testing.T) {
	n := generationNode(t)
	r, err := n.getRoom(uuid.NewString(), "", 500)
	if err != nil {
		t.Fatal(err)
	}
	enhanced, legacy := &peer{windows: 6}, &peer{slot: 1}
	for _, p := range []*peer{enhanced, legacy} {
		local, err := webrtc.NewTrackLocalStaticRTP(opus, "slot-0-audio", "slot-0")
		if err != nil {
			t.Fatal(err)
		}
		p.receives[0][audioMedia] = &outboundTrack{local: local}
		r.subscribe(p, []int{499, 498})
	}
	packet := &rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: 5}, Payload: []byte{0xf8, 0xff, 0xfe}}
	r.forward(r.routes.Load(), 499, audioMedia, 11, packet)
	if enhanced.receives[0][audioMedia].version != 0 || legacy.receives[0][audioMedia].version != 11 {
		t.Fatal("raw audio must reach the legacy receiver only")
	}
	// No audio or screen transceivers exist on secondary camera lanes.
	r.forward(r.routes.Load(), 498, audioMedia, 12, packet)
	r.forward(r.routes.Load(), 498, screenMedia, 13, packet)
}

func TestVideoWindowLayouts(t *testing.T) {
	for _, windows := range []int{6, 50, 100} {
		t.Run(strconv.Itoa(windows), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			n, err := Start(ctx, Options{Listen: "127.0.0.1:0", Token: strings.Repeat("x", 32), Capacity: 500})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(n.Close)
			room, id := uuid.NewString(), uuid.NewString()
			request := meetingmedia.Offer{Slot: 0, StageSize: 500, VideoWindows: windows}
			received := make(chan meetingPacket, windows+2)
			_, sink := connectMeetingLayout(t, ctx, n, room, id, request, func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
				packet, _, err := track.ReadRTP()
				if err == nil && track.Kind() == webrtc.RTPCodecTypeVideo && len(packet.Payload) == 2 {
					received <- meetingPacket{track.ID(), packet.Payload[1]}
				}
			})
			sdp := sink.LocalDescription().SDP
			if len(sink.GetTransceivers()) != windows+5 || validOffer(sdp, 0, 20, windows) ||
				validOffer(sdp, 0, 500, 0) || validOffer(sdp, 0, 500, windows-1) ||
				validOffer(strings.Replace(sdp, "m=audio", "m=video", 1), 0, 500, windows) {
				t.Fatal("accepted incorrect layout or transceiver count")
			}
			// A legacy publisher and a windowed receiver share the same room.
			tracks, _ := connectMeetingTracks(t, ctx, n, room, uuid.NewString(), 499, 500, "", nil)
			n.mu.Lock()
			r := n.rooms[room]
			n.mu.Unlock()
			table := r.routes.Load()
			target := table.stages[0]
			if len(table.mixTargets) != 1 || table.mixTargets[0] != target || target.windows != windows {
				t.Fatal("incorrect mixer recipients")
			}
			for lane, bundle := range target.receives {
				for media, out := range bundle {
					want := lane == 0 || lane < windows && media == cameraMedia
					if (out != nil) != want || out != nil && out.local.ID() != fmt.Sprintf("slot-%d-%s", lane, trackNames[media]) {
						t.Fatalf("unexpected track at lane %d media %d", lane, media)
					}
				}
			}
			put := func(slots []int, want int) {
				t.Helper()
				wire, err := json.Marshal(meetingmedia.Subscriptions{Slots: slots})
				if err != nil {
					t.Fatal(err)
				}
				resp := n.testCommand(http.MethodPut, room+"/peers/"+id, commandGeneration{}, wire)
				if resp.Code != want {
					t.Fatalf("%d subscriptions: got %d want %d", len(slots), resp.Code, want)
				}
				if want == 204 && len(resp.Header().Values(meetingmedia.SpeakerHeader)) != 1 {
					t.Fatal("no active-speaker header on successful update")
				}
			}
			page := make([]int, windows)
			for i := range page {
				page[i] = i + 1
			}
			page[windows-1] = 499
			put(page, 204)
			put(append(page, 450), 400)
			if target.selection.Load().at(windows-1).slot != 499 {
				t.Fatal("excess subscription changed the page")
			}
			// First display the source in the last camera lane, then move it
			// to lane zero. Only the latter should also carry its screen.
			tick := time.NewTicker(20 * time.Millisecond)
			defer tick.Stop()
			var seq uint16
			expect := func(want map[string]byte) {
				t.Helper()
				for len(want) > 0 {
					select {
					case <-ctx.Done():
						t.Fatalf("tracks not received: %v", want)
					case packet := <-received:
						if marker, ok := want[packet.id]; !ok || marker != packet.marker {
							t.Fatalf("incorrect track or payload: %+v", packet)
						}
						delete(want, packet.id)
					case <-tick.C:
						seq++
						for _, media := range []int{cameraMedia, screenMedia} {
							err := tracks[media].WriteRTP(&rtp.Packet{
								Header:  rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: uint32(seq) * 3000, Marker: true},
								Payload: []byte{0x10, byte(media)},
							})
							if err != nil {
								t.Fatal(err)
							}
						}
					}
				}
			}
			expect(map[string]byte{fmt.Sprintf("slot-%d-camera", windows-1): cameraMedia})
			screen := table.stages[499].publishes[screenMedia].Load()
			for screen == nil {
				select {
				case <-ctx.Done():
					t.Fatal("publisher screen did not start")
				case <-tick.C:
					seq++
					if err := tracks[screenMedia].WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: uint32(seq) * 3000, Marker: true}, Payload: []byte{0x10, screenMedia}}); err != nil {
						t.Fatal(err)
					}
					screen = table.stages[499].publishes[screenMedia].Load()
				}
			}
			screen.keyframeMu.Lock()
			screen.lastKeyframe = time.Time{}
			screen.keyframeMu.Unlock()
			r.requestForLane(target, windows-1, screenMedia)
			requested := func() bool {
				screen.keyframeMu.Lock()
				defer screen.keyframeMu.Unlock()
				return !screen.lastKeyframe.IsZero()
			}
			if requested() {
				t.Fatal("requested an invisible screen")
			}
			put([]int{499}, 204)
			if !requested() {
				t.Fatal("no PLI for newly selected screen")
			}
			expect(map[string]byte{"slot-0-camera": cameraMedia, "slot-0-screen": screenMedia})
			put([]int{}, 204)
		})
	}
}
