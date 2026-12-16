// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	codec "github.com/pion/opus"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/meetingmedia"
)

func TestRecordingRetention(t *testing.T) {
	base := t.TempDir()
	if _, err := openRecordStore(Options{RecordDir: "relative"}); err == nil {
		t.Fatal("relative archive accepted")
	}
	s := recordStore{dir: base, retention: time.Hour}
	expired, unmarked, newer, foreign := uuid.NewString(), uuid.NewString(), uuid.NewString(), "other"
	for _, name := range []string{expired, unmarked, newer, foreign} {
		path := filepath.Join(base, name)
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		if name != unmarked {
			mark := filepath.Join(path, ".tayga-recording-complete")
			if err := os.WriteFile(mark, []byte(name), 0600); err != nil {
				t.Fatal(err)
			}
			if name != newer {
				old := time.Now().Add(-2 * time.Hour)
				if err := os.Chtimes(mark, old, old); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	s.expire(time.Now())
	for _, name := range []string{expired, unmarked, newer, foreign} {
		_, err := os.Stat(filepath.Join(base, name))
		if os.IsNotExist(err) != (name == expired) {
			t.Fatal(name, err)
		}
	}
}

func TestRecordingMeeting(t *testing.T) {
	ff := os.Getenv("TAYGA_TEST_FFMPEG")
	if ff == "" {
		t.Skip("set TAYGA_TEST_FFMPEG to an absolute FFmpeg path")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	dir := filepath.Join(t.TempDir(), "recordings")
	if out := os.Getenv("TAYGA_TEST_ARCHIVE_PARENT"); out != "" {
		var err error
		dir, err = os.MkdirTemp(out, "record-test-")
		if err != nil {
			t.Fatal(err)
		}
		t.Log("Synthetic fixtures:", dir)
	}
	height := 360
	if os.Getenv("TAYGA_TEST_RECORD_4K") == "1" {
		height = 2160
	}
	size := fmt.Sprintf("%dx%d", height*16/9, height)
	n, err := Start(ctx, Options{Listen: "127.0.0.1:0", Token: strings.Repeat("x", 32), Capacity: 100, RecordDir: dir, RecordFFmpeg: ff, RecordHeight: height})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	server := httptest.NewTLSServer(n)
	defer server.Close()
	client := meetingmedia.Client{Origin: server.URL, HTTP: server.Client(), Token: n.token}
	room := uuid.NewString()
	var tracks [3][mediaCount]*webrtc.TrackLocalStaticRTP
	var encoders [3]*codec.Encoder
	ids := [3]string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	for i, id := range ids {
		var pc *webrtc.PeerConnection
		offer := meetingmedia.Offer{Slot: i, StageSize: 100, VideoWindows: 6}
		if i == 2 {
			offer.Audio = &meetingmedia.AudioChannels{Send: 512, Listen: 512}
		}
		tracks[i], pc = connectMeetingLayout(t, ctx, n, room, id, offer, nil)
		defer pc.Close()
		for pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(10 * time.Millisecond):
			}
		}
		encoders[i], err = codec.NewEncoder(codec.WithChannels(1), codec.WithSampleRate(48000), codec.WithBitrate(32000))
		if err != nil {
			t.Fatal(err)
		}
	}
	var seq uint16
	for _, layout := range []string{"grid", "speaker"} {
		id := uuid.NewString()
		cmd := meetingmedia.RecordingCommand{Owner: ids[0], Layout: layout, Screen: "separate"}
		if layout == "speaker" {
			cmd.Screen = "combined"
		}
		control := func(action string) string {
			cmd.Action = action
			var result meetingmedia.RecordingStatus
			if err := client.Call(ctx, http.MethodPut, room+"/recordings/"+id, cmd, &result); err != nil {
				t.Fatal(err)
			}
			return result.Status
		}
		if control("start") != "recording" || control("start") != "recording" {
			t.Fatal("idempotent start")
		}
		for k := range 60 {
			seq++
			for i := range tracks {
				var pcm [1920]byte
				var data [1275]byte
				for j := range 960 {
					x := math.Sin(2 * math.Pi * float64(500+i*800) * float64(j) / 48000)
					binary.LittleEndian.PutUint16(pcm[2*j:], uint16(int16(7000*x)))
				}
				length, e := encoders[i].Encode(pcm[:], data[:])
				if e != nil {
					t.Fatal(e)
				}
				write := func(kind int, rate uint32, payload []byte) {
					if e := tracks[i][kind].WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, Marker: true, SequenceNumber: seq, Timestamp: uint32(seq) * rate}, Payload: payload}); e != nil {
						t.Fatal(e)
					}
				}
				write(audioMedia, 960, data[:length])
				if k%5 == 0 && i < 2 {
					frame := windowCamera
					if i == 1 {
						frame = windowScreen
					}
					write(cameraMedia, 1800, append([]byte{0x10}, frame...))
					if i == 0 {
						write(screenMedia, 1800, append([]byte{0x10}, windowScreen...))
					}
				}
			}
			time.Sleep(voicePeriod)
		}
		status := control("stop")
		for status == "processing" && ctx.Err() == nil {
			time.Sleep(50 * time.Millisecond)
			status = control("status")
		}
		if status != "ready" {
			t.Fatal("render", layout, status)
		}
		base := filepath.Join(dir, id)
		files := []string{"conference.mp4"}
		if cmd.Screen == "separate" {
			files = append(files, "screen.mp4")
		} else if _, err := os.Stat(filepath.Join(base, "screen.mp4")); !os.IsNotExist(err) {
			t.Fatal("unexpected second screen")
		}
		for _, file := range files {
			args := []string{"-hide_banner", "-i", filepath.Join(base, file), "-map", "0:v:0", "-map", "0:a:0", "-f", "null", "-"}
			out, e := exec.CommandContext(ctx, ff, args...).CombinedOutput()
			if e != nil || !strings.Contains(string(out), "Video: h264") || !strings.Contains(string(out), "Audio: aac") || !strings.Contains(string(out), size) {
				t.Fatalf("%v %s", e, out)
			}
			t.Logf("%s: decoded %s H.264/AAC %s", layout, file, size)
		}
		for i, sid := range ids {
			data, e := os.ReadFile(filepath.Join(base, fmt.Sprintf("mic-%s.wav", sid)))
			if i == 2 {
				if !os.IsNotExist(e) {
					t.Fatal("excluded channel recorded")
				}
				continue
			}
			if e != nil || len(data) < 68000 || string(data[:4]) != "RIFF" {
				t.Fatalf("track %d: %v", i, e)
			}
			var samples [4800]int16
			for idx := range samples {
				samples[idx] = int16(binary.LittleEndian.Uint16(data[48044+idx*2:]))
			}
			mine, other := toneAmplitude(samples[:], float64(500+800*i)), toneAmplitude(samples[:], float64(1300-800*i))
			if mine < 2000 || other > 500 {
				t.Fatalf("wrong track %d %f/%f", i, mine, other)
			}
			t.Logf("mic %d expected tone %.0f, cross talk %.0f, private channel omitted", i, mine, other)
		}
	}
}

// A speaker switch or adaptive sender can change VP8 resolution without
// a new WebRTC track. The output must retain the timeline and both images.
func TestRecordingAdaptiveVP8(t *testing.T) {
	ff := os.Getenv("TAYGA_TEST_FFMPEG")
	if ff == "" {
		t.Skip("requires FFmpeg")
	}
	dir := t.TempDir()
	store := &recordStore{width: 640, height: 360, kbps: 700, ffmpeg: ff}
	w := &archiveWriter{job: &recordJob{store: store, path: dir}, duration: 1200 * time.Millisecond}
	v := &recordVideo{name: "adaptive.ivf"}
	w.video = map[string]*recordVideo{"adaptive": v}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	for phase, src := range []string{"white:s=640x480", "black:s=160x120", "white:s=480x360"} {
		encoded, err := exec.CommandContext(ctx, ff, "-nostdin", "-loglevel", "error", "-f", "lavfi", "-i", "color="+src, "-frames:v", "1", "-c:v", "libvpx", "-threads", "1", "-f", "ivf", "-").Output()
		if err != nil || len(encoded) < 54 {
			t.Fatalf("generate keyframe: %v", err)
		}
		for n := range 4 {
			if err := v.append(dir, encoded[44:], time.Duration(phase*4+n)*100*time.Millisecond); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.finalize(); err != nil {
		t.Fatal(err)
	}
	pixels, err := exec.CommandContext(ctx, ff, "-nostdin", "-loglevel", "error", "-i", filepath.Join(dir, "conference.mp4"), "-an", "-vf", "crop=32:32,scale=1:1,format=gray", "-f", "rawvideo", "-").Output()
	if err != nil || len(pixels) < 16 || pixels[2] < 200 || pixels[9] > 40 || pixels[15] < 200 {
		t.Fatalf("resolution changed and media was lost: %v, frames %v", err, pixels)
	}
	t.Logf("640x480 -> 160x120 -> 480x360 at fixed MP4 output size, center luminance %v", pixels)
}
