// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"encoding/binary"
	"encoding/pem"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/meetingmedia"
)

// Only the organizer's SFU has an archive. Each of the other two sends
// a distinct audio frequency over HTTPS, one outside the organizer's mix.
func TestBridgeRecording(t *testing.T) {
	ff := os.Getenv("TAYGA_TEST_FFMPEG")
	if os.Getenv("TAYGA_TEST_MEETING_MEDIA") != "1" || ff == "" {
		t.Skip("set TAYGA_TEST_MEETING_MEDIA=1 and TAYGA_TEST_FFMPEG to an absolute FFmpeg path")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const token = "local-testing-only-bridge-recording"
	base := t.TempDir()
	ca, archive := filepath.Join(base, "ca.pem"), filepath.Join(base, "archive")
	anchor := httptest.NewTLSServer(http.NotFoundHandler())
	cert := anchor.Certificate().Raw
	anchor.Close()
	must(os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), 0600))
	var nodes [3]*Node
	var servers [3]*httptest.Server
	defer func() {
		cancel()
		for _, node := range nodes {
			if node != nil {
				node.Close()
			}
		}
		for _, srv := range servers {
			if srv != nil {
				srv.Close()
			}
		}
	}()
	for i := range nodes {
		opts := Options{Listen: "127.0.0.1:0", Token: token, CAFile: ca, Capacity: 1}
		if i == 0 {
			opts.RecordDir, opts.RecordFFmpeg, opts.RecordHeight = archive, ff, 360
		}
		node, err := Start(ctx, opts)
		must(err)
		nodes[i], servers[i] = node, httptest.NewTLSServer(node)
	}
	room, recording := uuid.NewString(), uuid.NewString()
	slots := [3]int{0, 499, 301}
	ids := [3]string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	var tracks [3][mediaCount]*webrtc.TrackLocalStaticRTP
	var encoders [3]voiceEncoder
	var tones [3]voiceSum
	freq := [3]float64{500, 1300, 2100}
	for i, node := range nodes {
		offer := meetingmedia.Offer{
			StageSize: 500, Slot: slots[i], VideoWindows: 6,
			BridgeOrigin: servers[i].URL, Bridges: []string{servers[(i+1)%3].URL, servers[(i+2)%3].URL},
		}
		if i == 2 {
			offer.Audio = &meetingmedia.AudioChannels{Send: 512, Listen: 512}
		}
		var pc *webrtc.PeerConnection
		tracks[i], pc = connectMeetingLayout(t, ctx, node, room, ids[i], offer, nil)
		defer pc.Close()
		for pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(10 * time.Millisecond):
			}
		}
		for j := range voiceSamples {
			tones[i][j] = int32(7000 * math.Sin(2*math.Pi*freq[i]*float64(j)/48000))
		}
	}
	var seq uint16
	tick := time.NewTicker(voicePeriod)
	defer tick.Stop()
	publish := func() {
		t.Helper()
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-tick.C:
		}
		seq++
		for i := range tracks {
			write := func(medium int, number uint16, timestamp uint32, payload []byte) {
				if len(payload) == 0 {
					t.Fatal("empty RTP payload")
				}
				must(tracks[i][medium].WriteRTP(&rtp.Packet{
					Header:  rtp.Header{Version: 2, Marker: true, SequenceNumber: number, Timestamp: timestamp},
					Payload: payload,
				}))
			}
			write(audioMedia, seq, uint32(seq)*voiceSamples, encoders[i].encode(&tones[i], nil))
			if seq%5 == 0 && i < 2 {
				frame := windowCamera
				if i == 1 {
					frame = windowScreen
					write(screenMedia, seq/5, uint32(seq)*1800, append([]byte{0x10}, windowCamera...))
				}
				write(cameraMedia, seq/5, uint32(seq)*1800, append([]byte{0x10}, frame...))
			}
		}
	}
	nodes[0].mu.Lock()
	r := nodes[0].rooms[room]
	nodes[0].mu.Unlock()
	// The excluded voice must actually reach the receiving SFU. Its absence
	// in the file must not be a side effect of a missing bridge.
	for {
		publish()
		table := r.routes.Load()
		a, b := table.stages[slots[1]], table.stages[slots[2]]
		if a != nil && b != nil && a.id == ids[1] && b.id == ids[2] &&
			a.channels.Load().Effective().Send == 1 && b.channels.Load().Effective().Send == 512 {
			break
		}
	}
	t.Log("3 HTTPS SFUs connected; recorder receives local slot 0 and remote slots 499 (channel 1), 301 (channel 10)")
	c := meetingmedia.Client{Origin: servers[0].URL, HTTP: servers[0].Client(), Token: token}
	control := func(action string) string {
		t.Helper()
		cmd := meetingmedia.RecordingCommand{Owner: ids[0], Layout: "grid", Screen: "separate", Action: action}
		var status meetingmedia.RecordingStatus
		must(c.Call(ctx, http.MethodPut, room+"/recordings/"+recording, cmd, &status))
		return status.Status
	}
	if status := control("start"); status != "recording" {
		t.Fatal(status)
	}
	for range 65 {
		publish()
	}
	status := control("stop")
	for status == "processing" && ctx.Err() == nil {
		time.Sleep(50 * time.Millisecond)
		status = control("status")
	}
	if status != "ready" {
		t.Fatalf("recording status: %s", status)
	}
	dir := filepath.Join(archive, recording)
	checkAudio := func(source string, pcm []byte, expected [3]bool) {
		t.Helper()
		// 100 ms of mono PCM, half a second into the capture.
		var samples [4800]int16
		if len(pcm) < 48000+2*len(samples) {
			t.Fatalf("%s: only %d PCM bytes", source, len(pcm))
		}
		for i := range samples {
			samples[i] = int16(binary.LittleEndian.Uint16(pcm[48000+2*i:]))
		}
		var amp [3]float64
		for i, hz := range freq {
			amp[i] = toneAmplitude(samples[:], hz)
			if (expected[i] && amp[i] < 1500) || (!expected[i] && amp[i] > 500) {
				t.Fatalf("%s: unexpected amplitude %.0f at %.0f Hz", source, amp[i], hz)
			}
		}
		t.Logf("%s amplitudes at 500/1300/2100 Hz: %.0f/%.0f/%.0f", source, amp[0], amp[1], amp[2])
	}
	for i, id := range ids {
		wav, err := os.ReadFile(filepath.Join(dir, "mic-"+id+".wav"))
		if i == 2 {
			if !os.IsNotExist(err) {
				t.Fatal("unexpected archive for channel 10", err)
			}
			continue
		}
		must(err)
		if len(wav) < 44 || string(wav[:4]) != "RIFF" {
			t.Fatal("invalid microphone track")
		}
		checkAudio([]string{"local mic", "remote mic"}[i], wav[44:], [3]bool{i == 0, i == 1})
	}
	for _, file := range []string{"conference.mp4", "screen.mp4"} {
		decode := func(args ...string) []byte {
			t.Helper()
			params := []string{"-v", "error", "-nostdin", "-threads", "1", "-i", filepath.Join(dir, file)}
			raw, err := exec.CommandContext(ctx, ff, append(params, args...)...).Output()
			must(err)
			return raw
		}
		pcm := decode("-map", "0:a:0", "-ar", "48000", "-ac", "1", "-f", "s16le", "-")
		checkAudio(file, pcm, [3]bool{true, true, false})
		// Inspect actual luma, since a blank recording would decode too.
		frame := decode("-ss", "0.7", "-map", "0:v:0", "-frames:v", "1", "-pix_fmt", "yuv420p", "-f", "rawvideo", "-")
		if len(frame) != 640*360*3/2 {
			t.Fatalf("%s: unexpected frame size %d", file, len(frame))
		}
		if file == "conference.mp4" {
			a, b := frame[180*640+160], frame[180*640+480]
			if abs := math.Abs(float64(min(a, b))-100) + math.Abs(float64(max(a, b))-185); abs > 12 {
				t.Fatalf("local/remote cameras missing: luma %d, %d", a, b)
			}
			t.Logf("decoded camera grid 640x360, luma %d and %d", a, b)
		} else if y := frame[180*640+320]; y < 94 || y > 106 {
			t.Fatalf("remote screen missing: luma %d", y)
		} else {
			t.Logf("decoded remote screen 640x360, luma %d", y)
		}
	}
}
