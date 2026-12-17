// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
)

// Exercise all 50 SIP/WebRTC ports over actual UDP, SRTP, ICE and the SFU.
// Compare full reconstructed 720p VP8 frames, not just SDP or packet counts.
func TestHD50(t *testing.T) {
	if os.Getenv("TAYGA_TEST_HD") != "1" {
		t.Skip("opt-in HD capacity test")
	}
	const ports = 50
	ff := os.Getenv("TAYGA_TEST_FFMPEG")
	rooms := makeVideoRooms(t, 6, false, "", ports/2, func(_ *httptest.Server, c *Config) {
		c.HDPorts = ports
		c.Routes[2].Video = true
	})
	f := rooms[0]
	phoneFor := func(ext string) *phone {
		return &phone{sip: f.peer, audio: loopback(t), video: loopback(t), target: f.gw.LocalAddr(), extension: ext, id: uuid.NewString()}
	}
	var phones []*phone
	var frames [][]byte
	var payloads [][][]byte
	for i := range ports {
		color := fmt.Sprintf("0x%06x", 0x13b91*(i+1))
		b, err := exec.CommandContext(t.Context(), ff, "-v", "error", "-nostdin", "-f", "lavfi", "-i", "color=c="+color+":s=1280x720:r=30", "-frames:v", "1", "-threads", "1", "-c:v", "libvpx", "-f", "ivf", "pipe:1").Output()
		check(t, err)
		if len(b) < 54 || !isVP8Key(b[44:]) || binary.LittleEndian.Uint16(b[50:]) != 1280 || binary.LittleEndian.Uint16(b[52:]) != 720 {
			t.Fatal("not 720p")
		}
		for _, other := range frames {
			if bytes.Equal(other, b[44:]) {
				t.Fatal("indistinguishable streams")
			}
		}
		frames = append(frames, b[44:])
		payloads = append(payloads, (&codecs.VP8Payloader{}).Payload(1150, b[44:]))
		phones = append(phones, phoneFor(fmt.Sprint(700+i/2)+fmt.Sprint(i%2+1)))
	}
	for _, p := range phones {
		p.connect(t)
	}
	if len(f.server.hdPorts) != ports {
		t.Fatal("port leak or failed admission")
	}
	extra := phoneFor("7003")
	extra.request(t, "INVITE", 486)
	const warmup = 45
	const count = 150
	var steady atomic.Bool
	type stats struct{ good, foreign, initial int }
	results := make(chan stats, ports)
	for i, p := range phones {
		go func() {
			var tally stats
			defer func() { results <- tally }()
			var buf [2048]byte
			var frame []byte
			for {
				n, src, e := p.video.ReadFromUDP(buf[:])
				if e != nil {
					return
				}
				var pkt rtp.Packet
				var vp8 codecs.VP8Packet
				if pkt.Unmarshal(buf[:n]) != nil || src.String() != p.videoDest.String() || pkt.PayloadType != 97 {
					tally.foreign++
					continue
				}
				data, err := vp8.Unmarshal(pkt.Payload)
				if err != nil {
					continue
				}
				if vp8.S == 1 {
					frame = frame[:0]
				}
				frame = append(frame, data...)
				if pkt.Marker {
					if bytes.Equal(frame, frames[i^1]) {
						if steady.Load() {
							tally.good++
						} else {
							tally.initial++
						}
					} else if len(frame) >= len(frames[i^1]) {
						tally.foreign++
					}
					frame = frame[:0]
				}
			}
		}()
	}
	var seq [ports]uint16
	start := time.Now()
	for n := range count + warmup {
		if n == warmup {
			time.Sleep(150 * time.Millisecond)
			start = time.Now()
			steady.Store(true)
		}
		offset := n
		if n >= warmup {
			offset -= warmup
		}
		time.Sleep(time.Until(start.Add(time.Duration(offset) * time.Second / 30)))
		for i, p := range phones {
			for j, data := range payloads[i] {
				seq[i]++
				packet := rtp.Packet{Header: rtp.Header{Version: 2, Marker: j == len(payloads[i])-1, PayloadType: 97, SSRC: 1000 + uint32(i), SequenceNumber: seq[i], Timestamp: uint32(n+1) * 3000}, Payload: data}
				wire, e := packet.Marshal()
				check(t, e)
				_, e = p.video.WriteToUDP(wire, p.videoDest)
				check(t, e)
			}
		}
	}
	elapsed := time.Since(start)
	until := time.Now().Add(650 * time.Millisecond)
	for _, p := range phones {
		check(t, p.video.SetReadDeadline(until))
	}
	low, total, wrong, initial := count, 0, 0, 0
	for range phones {
		s := <-results
		low = min(low, s.good)
		total += s.good
		initial += s.initial
		wrong += s.foreign
	}
	t.Logf("ports=%d rooms=%d 1280x720 elapsed=%v complete=%d/%d min=%d foreign=%d warmup=%d/%d", ports, len(rooms), elapsed, total, count*ports, low, wrong, initial, warmup*ports)
	if low < count*95/100 || wrong != 0 || elapsed > 6*time.Second {
		t.Error("HD media delivery failed")
	}
	for _, p := range phones {
		p.request(t, "BYE", 200)
	}
	waitGateway(t, func() bool { return len(f.server.hdPorts) == 0 })
	extra = phoneFor("7001")
	extra.connect(t)
	extra.request(t, "BYE", 200)
	waitGateway(t, func() bool { return len(f.server.hdPorts) == 0 })
}

// Driven by test_hd.py in an isolated network namespace. The Python side
// checks decoded HD video from each callee before clearing all 50 dialogs.
func TestH323HDPorts(t *testing.T) {
	if os.Getenv("TAYGA_TEST_H323_HD") != "1" {
		t.Skip("requires H323Plus load driver")
	}
	ports := 50
	if n := os.Getenv("TAYGA_TEST_PORTS"); n != "" {
		var err error
		ports, err = strconv.Atoi(n)
		if err != nil || ports < 2 || ports > MaxHDPorts || ports%2 != 0 {
			t.Fatal("invalid port count")
		}
	}
	rooms := makeVideoRooms(t, 6, true, os.Getenv("TAYGA_TEST_FFMPEG"), ports/2, func(_ *httptest.Server, c *Config) {
		c.ForceVideoTranscode = os.Getenv("TAYGA_TEST_FORCE_TRANSCODE") == "1"
		c.HDPorts = ports
		c.MaxTranscodes = ports
		if file := os.Getenv("TAYGA_TEST_POOL"); file != "" {
			raw, err := os.ReadFile(file)
			check(t, err)
			check(t, json.Unmarshal(raw, &c.TranscodePool))
			if !c.TranscodePool.LocalFallback {
				c.FFmpeg = ""
			}
		}
	})
	s := rooms[0].server
	disruption := os.Getenv("TAYGA_TEST_DISRUPTION")
	injected := false
	t.Log("GATEWAY_READY")
	until := time.Now().Add(6 * time.Minute)
	active := false
	for time.Now().Before(until) {
		time.Sleep(time.Second / 10)
		s.mu.Lock()
		count := len(s.sessions)
		s.mu.Unlock()
		if !active && count == ports && len(s.hdPorts) == ports && len(s.transcodes) == ports {
			active = true
			t.Log("ALL_CONNECTED")
		}
		if active && disruption == "audio" && !injected {
			if _, err := os.Stat(os.Getenv("TAYGA_TEST_TRIGGER")); err == nil {
				// Inject a scheduling measurement only. Audio RTP must keep flowing.
				var w voiceWatch
				now := time.Now()
				w.observe(&s.priority, now.Add(-120*time.Millisecond), now, frameTime)
				injected = true
			}
		}
		if active && count == 0 && len(s.hdPorts) == 0 && len(s.transcodes) == 0 {
			t.Logf("TRUNK gaps=%d fixed=%d expired=%d old=%d missing_tail=%d", s.trunkRepair.gaps.Load(), s.trunkRepair.restored.Load(), s.trunkRepair.expired.Load(), s.trunkRepair.old.Load(), s.priority.budget.missingTail.Load())
			t.Logf("REPAIR gaps=%d fixed=%d expired=%d old=%d", s.repair.gaps.Load(), s.repair.restored.Load(), s.repair.expired.Load(), s.repair.old.Load())
			t.Logf("PRESSURE bursts=%d timeouts=%d", s.relayPressure.bursts.Load(), s.relayPressure.timeouts.Load())
			relay, received, converted := s.forwardedAVC.Load(), s.receivedAVC.Load(), s.convertedCameras.Load()
			t.Logf("VIDEO published_h264=%d received_h264=%d converted_cameras=%d", relay, received, converted)
			profile := os.Getenv("TAYGA_TEST_PROFILE")
			hevc, returned, translated := s.forwardedHEVC.Load(), s.receivedHEVC.Load(), s.translatedCameras.Load()
			t.Logf("VIDEO published_h265=%d received_h265=%d translated_frames=%d", hevc, returned, translated)
			hybrid := profile == "hybrid" && !s.forceVideoTranscode
			mixed := (profile == "mixed" || hybrid) && !s.forceVideoTranscode
			expected := uint64(ports)
			limited := os.Getenv("TAYGA_TEST_ENCODER_SLOTS")
			if limited != "" {
				slots, err := strconv.Atoi(limited)
				if err != nil || slots <= 0 || slots >= ports || !mixed || hybrid || disruption != "" || s.pool == nil {
					t.Fatal("invalid voice continuity fixture")
				}
				expected = uint64(slots)
			}
			if hybrid {
				expected = 6
				if raw := os.Getenv("TAYGA_TEST_HYBRID_CONVERSIONS"); raw != "" {
					value, err := strconv.Atoi(raw)
					if err != nil || value < 2 || value > ports-4 || value%2 != 0 {
						t.Fatal("invalid number of hybrid conversions")
					}
					expected = uint64(value)
				}
			}
			switch {
			case s.forceVideoTranscode:
				if relay+received+hevc+returned+translated != 0 || converted != uint64(ports) {
					t.Error("expected full transcoding")
				}
			case hybrid:
				if relay == 0 || hevc == 0 || received == 0 || returned == 0 || converted != 0 || translated == 0 {
					t.Error("expected native AVC, HEVC and direct conversion in separate rooms")
				}
			case mixed:
				if relay == 0 || hevc == 0 || converted+received+returned != 0 || translated == 0 {
					t.Error("expected single-pass translation")
				}
			case profile == "hevc":
				if relay+received+converted+translated != 0 || hevc == 0 || returned == 0 {
					t.Error("expected HEVC passthrough")
				}
			default:
				if relay == 0 || received == 0 || converted+translated+hevc+returned != 0 {
					t.Error("expected AVC passthrough")
				}
			}
			t.Logf("DSP threads=%d completed=%d", s.dsp.threads, s.dsp.completed.Load())
			if s.dsp.threads == 0 || os.Getenv("TAYGA_TEST_VOICE") == "1" && s.dsp.completed.Load() == 0 {
				t.Error("empty audio DSP")
			}
			priority := &s.priority
			priority.mu.Lock()
			t.Logf("PROTECT cuts=%d suspended=%d retries=%d active=%d", priority.cuts, priority.suspended, priority.retries, len(priority.jobs))
			budget := &priority.budget
			t.Logf("QUALITY full=%d medium=%d low=%d reductions=%d restores=%d alarms=%d", budget.frames[0].Load(), budget.frames[1].Load(), budget.frames[2].Load(), budget.reductions, budget.restores, budget.alarms)
			suspended, retries := priority.suspended, priority.retries
			if len(priority.jobs) != 0 {
				t.Error("unreleased video leases")
			}
			priority.mu.Unlock()
			if p := s.pool; p != nil {
				p.mu.Lock()
				if limited != "" {
					var slots uint64
					for _, n := range p.nodes {
						if accepts(n.Direction, true) {
							slots += uint64(n.Streams)
						}
					}
					if slots != expected || retries == 0 {
						t.Errorf("want %d slots and refused attempts, got %d slots and %d retries", expected, slots, retries)
					}
				}
				var starts, moves, failures uint64
				for _, n := range p.nodes {
					starts += n.starts
					failures += n.failures
					m := n.performance
					moves += m.moves
					t.Logf("ADAPT %s reports=%d fps=%.2f delay_ms=%d depth=%.1f reductions=%d moves=%d", n.Address, m.reports, m.fps, m.delay.Milliseconds(), m.backlog, m.reductions, m.moves)
					t.Logf("NODE %s %s starts=%d failures=%d frames=%d active=%d", n.Address, n.Direction, n.starts, n.failures, n.frames, n.active)
					if n.active != 0 || n.failures != 0 && disruption != "outage" || s.forceVideoTranscode && n.frames == 0 || !s.forceVideoTranscode && n.starts != 0 && (!mixed || n.Direction == "decode" || n.frames == 0) {
						t.Errorf("worker %s not healthy or unused", n.Address)
					}
				}
				if mixed && (starts < expected || starts > expected+moves+suspended+retries+failures) {
					t.Errorf("unexpected conversions, baseline %d, got %d", expected, starts)
				}
				if disruption == "outage" && (failures == 0 || starts < 2*expected) {
					t.Error("missing video worker interruption or restart")
				}
				if disruption == "audio" && (!injected || budget.frames[2].Load() == 0 || budget.restores == 0 || budget.alarms == 0) {
					t.Error("missing video protection or resumption")
				}
				if disruption == "slow" && (moves == 0 || starts < expected+moves) {
					t.Error("missing adaptive migration")
				}
				p.mu.Unlock()
			}
			t.Log("ALL_RELEASED")
			return
		}
	}
	t.Fatalf("unreleased ports or missing admissions, HD=%d encoders=%d", len(s.hdPorts), len(s.transcodes))
}
