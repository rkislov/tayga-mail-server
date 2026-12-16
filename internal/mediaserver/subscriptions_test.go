// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/meetingmedia"
)

func TestSubscriptionCommands(t *testing.T) {
	n := generationNode(t)
	id, session := uuid.NewString(), uuid.NewString()
	room, err := n.getRoom(id, "", 21)
	if err != nil {
		t.Fatal(err)
	}
	p := establishedPeer(t, session)
	p.slot = 3
	room.peers[session] = p
	n.peers++
	room.updateRoutes()
	path := id + "/peers/" + session
	current, next := commandGeneration{1, uuid.New()}, commandGeneration{2, uuid.New()}
	put := func(g commandGeneration, body string, status int) {
		t.Helper()
		res := n.testCommand(http.MethodPut, path, g, []byte(body))
		ack, valid := readGeneration(res.Header())
		if res.Code != status || !valid || (status == 204 || status == 404) && ack != g || status == 412 && ack.number != 0 {
			t.Fatalf("PUT %q: got %d ack %+v, want %d", body, res.Code, ack, status)
		}
	}
	put(current, `{"slots":[20,0,1,2,4,5]}`, 204)
	first, expires := p.selection.Load(), p.expires
	if first.at(0).slot != 20 || first.at(5).slot != 5 {
		t.Fatal("order not preserved")
	}
	for _, invalid := range []string{
		`{}`, `null`, `{"slots":null}`, `{"slots":[null]}`, `{"slots":[3]}`, `{"slots":[-1]}`,
		`{"slots":[21]}`, `{"slots":[500]}`, `{"slots":[0,1,0]}`, `{"slots":[0,1,2,4,5,6,7]}`,
		`{"slots":[],"slots":[0]}`, `{"slots":[]}{}`, `{"slots":[],"extra":1}`, strings.Repeat(" ", 1025),
	} {
		put(next, invalid, 400)
	}
	if p.selection.Load() != first || p.expires != expires || n.generations[id].commandGeneration != current {
		t.Fatal("malformed subscription changed the selection, lease or generation")
	}
	put(next, "", 204)
	put(current, `{"slots":[]}`, 412)
	if p.selection.Load() != first || !p.expires.After(expires) {
		t.Fatal("renewal or stale update changed the selection")
	}
	put(next, `{"slots":[20,0,1,2,4,5]}`, 204)
	if *p.selection.Load() != *first {
		t.Fatal("idempotent PUT restarted tracks")
	}
	put(next, `{"slots":[0,20]}`, 204)
	checkIndex := func(expected ...int) {
		t.Helper()
		total := 0
		for slot := range room.listeners {
			if list := room.listeners[slot].Load(); list != nil {
				for _, s := range *list {
					if s.lane >= len(expected) || expected[s.lane] != slot || s.target != p || p.selection.Load().at(s.lane) != s {
						t.Fatalf("stale index for publisher %d lane %d", slot, s.lane)
					}
					total++
				}
			}
		}
		if total != len(expected) {
			t.Fatalf("subscriptions = %d, want %d", total, len(expected))
		}
	}
	checkIndex(0, 20)
	put(next, `{"slots":[]}`, 204)
	checkIndex()
	put(next, `{"slots":[5]}`, 204)
	expectCommand(t, n, http.MethodDelete, path, next, 204)
	checkIndex()
	put(next, `{"slots":[5]}`, 404)

	legacy, err := n.getRoom(uuid.NewString(), "", 20)
	if err != nil {
		t.Fatal(err)
	}
	p = establishedPeer(t, session)
	legacy.peers[session] = p
	n.peers++
	path = legacy.id + "/peers/" + session
	put(next, `{"slots":[1]}`, 400)
	put(next, "", 204)
}

func TestSubscriptionConcurrentSwitch(t *testing.T) {
	n := generationNode(t)
	room, err := n.getRoom(uuid.NewString(), "", meetingmedia.MaxStageSize)
	if err != nil {
		t.Fatal(err)
	}
	p := establishedPeer(t, uuid.NewString())
	local, err := webrtc.NewTrackLocalStaticRTP(vp8, "video", "test")
	if err != nil {
		t.Fatal(err)
	}
	out := &outboundTrack{local: local}
	p.receives[0][cameraMedia] = out
	room.peers[p.id] = p
	n.peers++
	room.updateRoutes()
	room.subscribe(p, []int{499})
	first := p.selection.Load().at(0)
	var wg sync.WaitGroup
	for _, slot := range []int{2, 499} {
		wg.Go(func() {
			for seq := range 2000 {
				room.forward(room.routes.Load(), slot, cameraMedia, uint64(slot), &rtp.Packet{Header: rtp.Header{SequenceNumber: uint16(seq)}})
			}
		})
	}
	for range 250 {
		room.subscribe(p, []int{2})
		room.subscribe(p, []int{499})
	}
	wg.Wait()
	room.forward(room.routes.Load(), 499, cameraMedia, 499, &rtp.Packet{Header: rtp.Header{SequenceNumber: 2200}})
	current := p.selection.Load().at(0)
	last := out.lastSeq
	out.forward(first, 501, &rtp.Packet{Header: rtp.Header{SequenceNumber: 2300}}, cameraMedia)
	if current == first || out.binding != current || out.lastSeq != last {
		t.Fatal("stale RTP from a previous subscription reached the output")
	}
}

func TestLargeRoomSwitchesRTP(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	n, err := Start(ctx, Options{Listen: "127.0.0.1:0", Token: strings.Repeat("t", 32), Capacity: 500})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Close)
	roomID, receiver := uuid.NewString(), uuid.NewString()
	type sample struct {
		name   string
		packet *rtp.Packet
	}
	incoming := make(chan sample, 100)
	_, sink := connectMeetingTracks(t, ctx, n, roomID, receiver, 0, 500, "", func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			packet, _, err := track.ReadRTP()
			if err != nil {
				return
			}
			select {
			case incoming <- sample{track.ID(), packet}:
			case <-ctx.Done():
				return
			}
		}
	})
	if len(sink.GetTransceivers()) != 21 {
		t.Fatalf("large room negotiated %d transceivers", len(sink.GetTransceivers()))
	}
	sdp := sink.LocalDescription().SDP
	if !validOffer(sdp, 20, 21, 0) || validOffer(sdp, 0, 20, 0) || validOffer(strings.Replace(sdp, "a=recvonly", "a=sendonly", 1), 0, 500, 0) {
		t.Fatal("invalid large meeting offer validation")
	}
	for _, invalid := range []meetingmedia.Offer{
		{Slot: -1, StageSize: 500, SDP: sdp}, {Slot: 500, StageSize: 500, SDP: sdp},
		{Slot: 0, StageSize: 501, SDP: sdp}, {Slot: 0, StageSize: 500, SDP: sdp, Upstream: "https://upstream.invalid"},
	} {
		if _, err := n.connect(ctx, roomID, uuid.NewString(), invalid); err != meetingmedia.ErrInvalid {
			t.Fatalf("bad large-room offer returned %v", err)
		}
	}
	a, _ := connectMeetingTracks(t, ctx, n, roomID, uuid.NewString(), 3, 500, "", nil)
	b, _ := connectMeetingTracks(t, ctx, n, roomID, uuid.NewString(), 499, 500, "", nil)
	n.mu.Lock()
	room := n.rooms[roomID]
	n.mu.Unlock()
	sources := room.routes.Load().stages
	seq := map[int]uint16{3: 9000, 499: 200}
	send := func(slot int) {
		tracks := a
		if slot == 499 {
			tracks = b
		}
		seq[slot]++
		for media, track := range tracks {
			packet := &rtp.Packet{
				Header:  rtp.Header{Version: 2, SequenceNumber: seq[slot], Timestamp: uint32(seq[slot]) * 3000, Marker: true},
				Payload: []byte{0x10, byte(slot >> 8), byte(slot), byte(media)},
			}
			if err := track.WriteRTP(packet); err != nil {
				t.Fatal(err)
			}
		}
	}
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	// Publish 3 before 499, so switching from 499 to 3 must accept an
	// older publisher version and rebase a very different RTP clock.
	for _, slot := range []int{3, 499} {
		for sources[slot].publishes[0].Load() == nil || sources[slot].publishes[1].Load() == nil || sources[slot].publishes[2].Load() == nil {
			select {
			case <-ctx.Done():
				t.Fatal("publisher did not establish", slot)
			case <-ticker.C:
				send(slot)
			case <-incoming:
				t.Fatal("received an unrequested stream")
			}
		}
	}
	select {
	case <-incoming:
		t.Fatal("initial selection was not empty")
	case <-time.After(60 * time.Millisecond):
	}
	selectSlots := func(body string) {
		t.Helper()
		res := n.testCommand(http.MethodPut, roomID+"/peers/"+receiver, commandGeneration{}, []byte(body))
		if res.Code != http.StatusNoContent {
			t.Fatal(res.Code)
		}
	}
	last := map[string]*rtp.Packet{}
	expect := func(slots ...int) {
		t.Helper()
		want := map[string][3]byte{}
		for lane, slot := range slots {
			for medium, kind := range trackNames {
				want[fmt.Sprintf("slot-%d-%s", lane, kind)] = [3]byte{byte(slot >> 8), byte(slot), byte(medium)}
			}
		}
		seen := map[string]bool{}
		for {
			var settled <-chan time.Time
			write := ticker.C
			if len(seen) == len(want) {
				settled = time.After(60 * time.Millisecond)
				write = nil
			}
			select {
			case <-ctx.Done():
				t.Fatalf("waiting for %v, received %v", want, seen)
			case <-settled:
				return
			case <-write:
				send(3)
				send(499)
			case s := <-incoming:
				p := s.packet
				expected, ok := want[s.name]
				if !ok || len(p.Payload) != 4 || expected != [3]byte(p.Payload[1:]) {
					t.Fatalf("unexpected RTP on %s: %v", s.name, p.Payload)
				}
				if prev := last[s.name]; prev != nil && !seen[s.name] {
					step := uint32(3000)
					if expected[2] == audioMedia {
						step = 960
					}
					if p.SequenceNumber != prev.SequenceNumber+1 || p.Timestamp != prev.Timestamp+step || p.SSRC != prev.SSRC {
						t.Fatalf("discontinuous RTP %s seq %d -> %d ts %d -> %d", s.name, prev.SequenceNumber, p.SequenceNumber, prev.Timestamp, p.Timestamp)
					}
				}
				seen[s.name], last[s.name] = true, p
			}
		}
	}
	selectSlots(`{"slots":[499,3]}`)
	expect(499, 3)
	selectSlots(`{"slots":[3]}`)
	expect(3)

	// RTCP feedback must follow the selected source, not output lane zero.
	source := sources[3].publishes[cameraMedia].Load()
	source.keyframeMu.Lock()
	source.lastKeyframe = time.Time{}
	source.keyframeMu.Unlock()
	for {
		select {
		case <-ctx.Done():
			t.Fatal("no PLI for selected publisher")
		case <-ticker.C:
			if err := sink.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: last["slot-0-camera"].SSRC}}); err != nil {
				t.Fatal(err)
			}
		}
		source.keyframeMu.Lock()
		got := !source.lastKeyframe.IsZero()
		source.keyframeMu.Unlock()
		if got {
			break
		}
	}
	selectSlots(`{"slots":[]}`)
	send(3)
	send(499)
	select {
	case s := <-incoming:
		t.Fatal("received RTP after unsubscribe", s.name)
	case <-time.After(80 * time.Millisecond):
	}
}
