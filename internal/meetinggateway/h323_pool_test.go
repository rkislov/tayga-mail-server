// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"context"
	"net"
	"os"
	"testing"
	"time"

	"github.com/tayga/tms/internal/meetings"
)

// Two H.323 callers use a single H.225 port and SIP trunk. Each room has
// a real WebRTC publisher. The Python fixture verifies each caller's tone
// and two different colours. The SIP leg returns camera only to its own room.
func TestSIPH323Pool(t *testing.T) {
	if os.Getenv("TAYGA_TEST_H323_POOL") != "1" {
		t.Skip("requires isolated H.323 pool on loopback")
	}
	ffmpeg := os.Getenv("TAYGA_TEST_FFMPEG")
	rooms := makeVideoRooms(t, 6, true, ffmpeg, 2)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()

	var camera, audio [2]*net.UDPConn
	var publishers [2]*meeting
	var voice, video, slides [2][]byte
	for i, f := range rooms {
		publishers[i], camera[i], audio[i] = testVideoSource(t, f, ffmpeg, 6)
		video[i] = videoFrame(t, ffmpeg, vp8Codec, []string{"red", "white"}[i])
		slides[i] = videoFrame(t, ffmpeg, vp8Codec, []string{"white", "blue"}[i])
		voice[i] = tone(0, float64(700+400*i))
		go func() { _ = publishers[i].publishVoice(ctx) }()
	}
	t.Log("GATEWAY_READY 7001 7011")
	state := func(i int, screen bool) string {
		f := rooms[i]
		id := publishers[i].admission.Session
		st, err := f.svc.State(ctx, f.guest, f.id, id, meetings.MediaState{Mic: true, Camera: true, Screen: screen})
		check(t, err)
		for _, p := range st.Participants {
			if p.ID != id && p.Camera {
				return p.ID
			}
		}
		return ""
	}
	var ids [2]string
	for ids[0] == "" || ids[1] == "" {
		select {
		case <-ctx.Done():
			t.Fatal("missing H.323 participants")
		case <-time.After(100 * time.Millisecond):
		}
		ids = [2]string{state(0, true), state(1, true)}
	}
	t.Log("BOTH_ADMITTED")
	var rejoined bool
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	var frame uint16
	for seq := uint16(1); seq <= 800; seq++ {
		<-tick.C
		if seq == 300 {
			check(t, rooms[0].svc.Leave(rooms[0].owner, rooms[0].id, ids[0]))
			t.Log("FIRST_TERMINAL_RELEASED")
		}
		if seq >= 320 && seq%20 == 0 {
			if id := state(1, seq < 640); id != ids[1] {
				t.Fatal("interrupted unrelated call")
			}
			if id := state(0, seq < 640); id != "" && id != ids[0] {
				if !rejoined {
					t.Log("FIRST_TERMINAL_REJOINED")
					rejoined = true
				}
				ids[0] = id
			}
		}
		next := seq * 15 / 50
		for i, pub := range publishers {
			sendPacket(t, audio[i], pub.trunk.audio.conn.LocalAddr().(*net.UDPAddr), seq, 0, uint32(seq)*160, voice[i])
			if next > frame {
				sendToSFU(t, pub.camera, next, video[i])
				if seq >= 30 && seq < 640 {
					sendToSFU(t, pub.screen, next, slides[i])
				}
			}
		}
		frame = next
	}
	if !rejoined {
		t.Fatal("pool line did not return")
	}
	for i, f := range rooms {
		verifyVideo(t, camera[i], ffmpeg, vp8Codec, 96, video[i], []int{81, 235}[i], "")
		check(t, f.svc.Leave(f.owner, f.id, ids[i]))
	}
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		s := rooms[0].server
		s.mu.Lock()
		active := len(s.sessions)
		s.mu.Unlock()
		if active == 0 && len(s.transcodes) == 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("SIP dialog or transcoder remained allocated")
		}
	}
	t.Log("POOL_DONE 2 isolated rooms, 3 calls, no SIP slots or transcoders retained")
}
