// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	codec "github.com/pion/opus"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/meetingmedia"
)

// Each 20 ms frame contains an integral number of periods of both test tones.
// Measure quadrature amplitude, as Opus introduces an unknown phase delay.
func toneAmplitude(samples []int16, hz float64) float64 {
	var re, im float64
	for i, sample := range samples {
		sin, cos := math.Sincos(2 * math.Pi * hz * float64(i) / 48000)
		re += float64(sample) * cos
		im += float64(sample) * sin
	}
	return 2 * math.Hypot(re, im) / float64(len(samples))
}

func TestRoomMixLoopback(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	n, err := Start(ctx, Options{Listen: "127.0.0.1:0", Token: strings.Repeat("x", 32), Capacity: 500})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Close)
	server := httptest.NewTLSServer(n)
	defer server.Close()
	client := meetingmedia.Client{Origin: server.URL, HTTP: server.Client(), Token: n.token}
	room := uuid.NewString()
	ids := [3]string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	const first, second = 500, 1300
	type observation struct {
		receiver int
		a, b     float64
		err      error
	}
	results := make(chan observation, 128)
	var connections [3]*webrtc.PeerConnection
	var sources [2]*webrtc.TrackLocalStaticRTP
	for i, id := range ids {
		dec, err := codec.NewDecoderWithOutput(48000, 1)
		if err != nil {
			t.Fatal(err)
		}
		receive := func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
			var pcm [voiceSamples * 6]int16
			for {
				packet, _, err := track.ReadRTP()
				if err != nil {
					return
				}
				sample := observation{receiver: i}
				if track.ID() != "slot-0-audio" || track.Codec().MimeType != webrtc.MimeTypeOpus {
					sample.err = fmt.Errorf("unexpected mix track %s/%s", track.ID(), track.Codec().MimeType)
				} else if size, err := dec.DecodeToInt16(packet.Payload, pcm[:]); err != nil || size != voiceSamples {
					sample.err = fmt.Errorf("mix decode: %d samples, %v", size, err)
				} else {
					sample.a = toneAmplitude(pcm[:voiceSamples], first)
					sample.b = toneAmplitude(pcm[:voiceSamples], second)
				}
				select {
				case results <- sample:
				case <-ctx.Done():
					return
				}
			}
		}
		tracks, pc := connectMeetingLayout(t, ctx, n, room, id, meetingmedia.Offer{Slot: i, StageSize: 500, VideoWindows: 6}, receive)
		connections[i] = pc
		if i < len(sources) {
			sources[i] = tracks[audioMedia]
		}
	}
	// No camera subscriptions. All three must receive the room audio mix,
	// including the participant who publishes nothing at all.
	ticker := time.NewTicker(voicePeriod)
	defer ticker.Stop()
	for _, pc := range connections {
		for pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
			select {
			case <-ctx.Done():
				t.Fatal("WebRTC did not connect", pc.ConnectionState())
			case <-ticker.C:
			}
		}
	}
	var send [2]func(uint16)
	for i, hz := range []float64{first, second} {
		enc, err := codec.NewEncoder(codec.WithSampleRate(48000), codec.WithChannels(1), codec.WithBitrate(32000), codec.WithApplication(codec.ApplicationVoIP))
		if err != nil {
			t.Fatal(err)
		}
		var pcm [voiceSamples * 2]byte
		level := []float64{11000, 4000}[i]
		for j := range voiceSamples {
			s := int16(level * math.Sin(2*math.Pi*hz*float64(j)/48000))
			binary.LittleEndian.PutUint16(pcm[2*j:], uint16(s))
		}
		send[i] = func(seq uint16) {
			var payload [1275]byte
			size, err := enc.Encode(pcm[:], payload[:])
			if err != nil {
				t.Fatal(err)
			}
			err = sources[i].WriteRTP(&rtp.Packet{
				Header:  rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: uint32(seq) * voiceSamples},
				Payload: payload[:size],
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	var seq uint16
	const tenth = 1 << 9
	for _, phase := range []struct {
		name        string
		speaker     int
		both, split bool
	}{
		{"shared", 0, true, false},
		{"channel-10", 1, true, true},
		{"first-muted", 1, false, false},
	} {
		// Set the masks through the authenticated peer API. Subsequent
		// renewals omit the header and must retain the selected channel.
		// B still hears loud A on channel one while the passive listener
		// hears only B. This distinguishes filtering from muting A globally.
		if phase.split || !phase.both {
			shared := meetingmedia.AudioChannels{Send: 1, Listen: 1}
			masks := [3]meetingmedia.AudioChannels{shared, shared, shared}
			if phase.split {
				masks = [3]meetingmedia.AudioChannels{
					{Send: 1, Listen: 1 | tenth},
					{Send: tenth, Listen: 1},
					{Send: 0, Listen: tenth},
				}
			}
			for i, id := range ids {
				selected, err := client.WithAudio(&masks[i]).Refresh(ctx, room, id, nil)
				if err != nil {
					t.Fatalf("%s: set %s for peer %d: %v", phase.name, masks[i].Header(), i, err)
				}
				if phase.split && i == 2 && selected != "" && selected != ids[1] {
					t.Fatal("channel 10 exposed an inaudible speaker when changing the mask")
				}
			}
		}
		var consecutive [3]int
		var last [3]observation
		var selected, channelOne string
		for selected != ids[phase.speaker] || phase.split && channelOne != ids[0] || min(consecutive[0], consecutive[1], consecutive[2]) < 8 {
			select {
			case <-ctx.Done():
				t.Fatalf("phase %s: correct frames %v, levels %+v, speaker matches %t", phase.name, consecutive, last, selected == ids[phase.speaker])
			case <-ticker.C:
				seq++
				if phase.both {
					send[0](seq)
				}
				send[1](seq)
				selected, err = client.Refresh(ctx, room, ids[2], nil)
				if err != nil {
					t.Fatal(err)
				}
				if phase.split {
					channelOne, err = client.Refresh(ctx, room, ids[1], nil)
					if err != nil {
						t.Fatal(err)
					}
					if selected != "" && selected != ids[1] || channelOne != "" && channelOne != ids[0] {
						t.Fatal("active speaker leaked across channels 1 and 10")
					}
				}
			case s := <-results:
				if s.err != nil {
					t.Fatal(s.err)
				}
				last[s.receiver] = s
				wantA := phase.both && s.receiver != 0 && !(phase.split && s.receiver == 2)
				wantB := s.receiver != 1
				if (wantA && s.a > 900 || !wantA && s.a < 180) && (wantB && s.b > 650 || !wantB && s.b < 180) {
					consecutive[s.receiver]++
				} else {
					consecutive[s.receiver] = 0
				}
			}
		}
		t.Logf("%s, listener speaker %d, received 500/1300 Hz amplitudes: A %.0f/%.0f B %.0f/%.0f listener %.0f/%.0f", phase.name, phase.speaker, last[0].a, last[0].b, last[1].a, last[1].b, last[2].a, last[2].b)
	}
}
