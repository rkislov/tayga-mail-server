// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	codec "github.com/pion/opus"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/meetingmedia"
	"github.com/tayga/tms/internal/meetings"
)

// A full webinar stage, one downstream viewer and a fresh stage/edge pair
// after an outage. The viewer must receive the stage without publishing or
// producing a second archive on the downstream SFU.
func TestRecordingWebinarFailover(t *testing.T) {
	ff := os.Getenv("TAYGA_TEST_FFMPEG")
	if ff == "" {
		t.Skip("requires FFmpeg")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const stage = meetingmedia.WebinarStageSize
	const token = "local-webinar-recording-test-token"
	cfg := config.MeetingsConfig{Recording: true, AutoRecord: true, MediaTokenEnv: "TAYGA_WEBINAR_RECORDING_TOKEN", MediaCAFile: filepath.Join(t.TempDir(), "ca.pem")}
	t.Setenv(cfg.MediaTokenEnv, token)
	anchor := httptest.NewTLSServer(http.NotFoundHandler())
	der := anchor.Certificate().Raw
	anchor.Close()
	must(os.WriteFile(cfg.MediaCAFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600))
	var nodes [4]*Node
	var servers [4]*httptest.Server
	defer func() {
		cancel()
		for _, node := range nodes {
			if node != nil {
				node.Close()
			}
		}
		for _, server := range servers {
			if server != nil {
				server.Close()
			}
		}
	}()
	for i := range nodes {
		n, err := Start(ctx, Options{Listen: "127.0.0.1:0", Token: token, CAFile: cfg.MediaCAFile, Capacity: stage,
			RecordDir: filepath.Join(t.TempDir(), "archive"), RecordHeight: 360, RecordFFmpeg: ff, RecordAudio: "aac"})
		must(err)
		nodes[i] = n
		servers[i] = httptest.NewTLSServer(n)
		cfg.Nodes = append(cfg.Nodes, config.MeetingNodeConfig{URL: servers[i].URL, Capacity: stage})
	}
	s, err := meetings.Start(ctx, cfg)
	must(err)
	defer s.Close()
	var accounts [stage + 1]meetings.Account
	var joined [stage + 1]meetings.Join
	opt := meetings.CreateOptions{Title: "Webinar", Webinar: true}
	for i := range accounts {
		id := fmt.Sprintf("user%d", i)
		accounts[i] = meetings.Account{TenantID: "org", UserID: id, Email: id + "@example.test"}
		if i > 0 && i < stage {
			opt.Speakers = append(opt.Speakers, accounts[i].Email)
		}
	}
	room, err := s.Create(accounts[0], opt)
	must(err)
	for i, a := range accounts {
		joined[i], err = s.Join(a, room.ID)
		must(err)
		if i < stage && joined[i].Slot != i || i == stage && joined[i].Slot != -1 {
			t.Fatalf("wrong slot for peer %d", i)
		}
	}
	poll := func(i int, action string) meetings.State {
		t.Helper()
		st, err := s.Sync(ctx, accounts[i], room.ID, joined[i].Session, meetings.StateRequest{RecordingAction: action})
		must(err)
		return st
	}
	tone := func(slot int) float64 { return float64(500 + slot*300) }
	var parts [2]string
	for phase := range parts {
		if phase > 0 {
			nodes[0].cancel()
			<-nodes[0].done
			for i := range accounts {
				if st := poll(i, ""); !st.Reconnect || !st.Recording || st.RecordingPart != 2 {
					t.Fatalf("webinar recovery not requested for peer %d", i)
				}
			}
		}
		var peers [stage + 1]*clusterRTPPeer
		received := make(chan string, stage*mediaCount)
		for i, j := range joined {
			p := newClusterRTPPeer(t, ctx, j, nil)
			peers[i] = p
			if i == stage {
				p.pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
					if _, _, err := track.ReadRTP(); err == nil {
						received <- track.ID()
					}
				})
			}
			answer, err := s.Negotiate(ctx, accounts[i], room.ID, j.Session, p.pc.LocalDescription().SDP)
			must(err)
			must(p.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}))
		}
		for i, p := range peers {
			for p.pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
				select {
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-time.After(10 * time.Millisecond):
				}
			}
			st := poll(i, "")
			if !st.Recording || !st.RecordingAutomatic || st.RecordingPart != phase+1 || st.CanRecord != (i == 0) || (st.RecordingID != "") != (i == 0) || st.CanManageAudio {
				t.Fatalf("webinar recording state, peer %d, phase %d", i, phase)
			}
			if i == 0 {
				parts[phase] = st.RecordingID
			}
		}
		waiting := map[string]bool{"slot-0-screen": true}
		var encoders [stage]*codec.Encoder
		var pcm [stage][voiceSamples * 2]byte
		for i := range stage {
			encoders[i], err = codec.NewEncoder(codec.WithSampleRate(48000), codec.WithChannels(1), codec.WithBitrate(32000))
			must(err)
			for j := range voiceSamples {
				sample := int16(7000 * math.Sin(2*math.Pi*tone(i)*float64(j)/48000))
				binary.LittleEndian.PutUint16(pcm[i][2*j:], uint16(sample))
			}
			waiting[fmt.Sprintf("slot-%d-camera", i)] = true
			waiting[fmt.Sprintf("slot-%d-audio", i)] = true
		}
		for seq := uint16(1); seq <= 30 || len(waiting) > 0; seq++ {
			if ctx.Err() != nil || seq > 250 {
				t.Fatalf("missing stage feeds at viewer: %v", waiting)
			}
			for i, p := range peers[:stage] {
				send := func(kind int, rate uint32, payload []byte) {
					must(p.tracks[kind].WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, Marker: true, SequenceNumber: seq, Timestamp: uint32(seq) * rate}, Payload: payload}))
				}
				var payload [1275]byte
				n, err := encoders[i].Encode(pcm[i][:], payload[:])
				must(err)
				send(audioMedia, voiceSamples, payload[:n])
				send(cameraMedia, 1800, append([]byte{0x10}, windowCamera...))
				if i == 0 {
					send(screenMedia, 1800, append([]byte{0x10}, windowScreen...))
				}
			}
			time.Sleep(voicePeriod)
			for len(received) > 0 {
				delete(waiting, <-received)
			}
		}
		if phase == 1 {
			st := poll(0, "stop")
			for st.RecordingStatus == "processing" && ctx.Err() == nil {
				time.Sleep(50 * time.Millisecond)
				st = poll(0, "")
			}
			if st.RecordingStatus != "ready" || st.Recording || poll(stage, "").Recording {
				t.Fatal("webinar failed to finalize", st.RecordingStatus)
			}
		}
		t.Logf("part %d: six live stage cameras, six Opus inputs and one screen reached a receive-only viewer through a downstream SFU", phase+1)
	}
	nodes[0].Close()
	for phase, id := range parts {
		base := filepath.Join(nodes[phase*2].recorder.dir, id)
		raw, err := os.ReadFile(filepath.Join(base, "manifest.json"))
		must(err)
		var m archiveManifest
		must(json.Unmarshal(raw, &m))
		if !m.Automatic || m.GroupID != parts[0] || m.Part != phase+1 || m.ID != id || m.State != "ready" || m.Microphones != stage || m.VideoTracks != stage+1 || m.Scope != meetingmedia.ArchiveScope("org", accounts[0].UserID, room.ID) {
			t.Fatalf("invalid webinar archive: %+v", m)
		}
		// Require distinct, correctly labelled AAC streams, not just six files.
		for i, j := range joined[:stage] {
			path := filepath.Join(base, "mic-"+j.Session+".m4a")
			pcm, e := exec.CommandContext(ctx, ff, "-loglevel", "error", "-xerror", "-i", path, "-f", "s16le", "-ac", "1", "-ar", "48000", "-").Output()
			must(e)
			if len(pcm) < 48000 {
				t.Fatal("short microphone track", i)
			}
			var samples [4800]int16
			start := (len(pcm)/4 - len(samples)/2) * 2
			for k := range samples {
				samples[k] = int16(binary.LittleEndian.Uint16(pcm[start+2*k:]))
			}
			for source := range stage {
				level := toneAmplitude(samples[:], tone(source))
				if source == i && level < 1500 || source != i && level > 500 {
					t.Fatalf("part %d, microphone %d, source %d, unexpected amplitude %.0f", m.Part, i, source, level)
				}
			}
		}
		entries, err := os.ReadDir(nodes[phase*2+1].recorder.dir)
		must(err)
		if len(entries) != 0 {
			t.Fatal("viewer SFU started its own recording")
		}
		output, err := exec.CommandContext(ctx, ff, "-loglevel", "error", "-xerror", "-i", filepath.Join(base, "conference.mp4"), "-map", "0:v:0", "-map", "0:a:0", "-f", "null", "-").CombinedOutput()
		if err != nil {
			t.Fatalf("failed to decode part %d: %v %s", m.Part, err, output)
		}
		t.Logf("same archive, part %d on SFU %d: MP4 decoded, 6 separate AAC tracks decoded and distinguished by tone, no viewer archive", m.Part, phase*2)
	}
}
