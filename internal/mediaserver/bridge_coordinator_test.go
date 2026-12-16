// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/meetingmedia"
	"github.com/tayga/tms/internal/meetings"
)

// Each SFU is deliberately too small for the room. All membership changes
// and SDP offers go through meetings.Service, including after the outage.
func TestCoordinatedBridgeRecovery(t *testing.T) {
	runCoordinatedBridge(t, 21, 12, 25*time.Second, false)
}

// Two saturated 250-seat SFUs and one standby. Use one remote and one
// local subscription per client; the normal 21-seat case has a third lane.
func TestCoordinatedBridge500(t *testing.T) {
	if os.Getenv("TAYGA_MEETING_BRIDGE_500") != "1" {
		t.Skip("set TAYGA_MEETING_BRIDGE_500=1 for 500 real loopback clients")
	}
	runCoordinatedBridge(t, 500, 250, 60*time.Second, false)
}

func TestRecordingCoordinatedFailover(t *testing.T) {
	if os.Getenv("TAYGA_TEST_FFMPEG") == "" {
		t.Skip("requires FFmpeg")
	}
	runCoordinatedBridge(t, 21, 12, 45*time.Second, true)
}

func runCoordinatedBridge(t *testing.T, count, capacity int, timeout time.Duration, record bool) {
	const token = "local-symmetric-coordinator-test-key"
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.MeetingsConfig{Recording: record, AutoRecord: record, RoomCapacity: count, NodesPerRoom: 2, MediaTokenEnv: "TAYGA_COORDINATED_BRIDGE_TOKEN", MediaCAFile: filepath.Join(t.TempDir(), "ca.pem")}
	t.Setenv(cfg.MediaTokenEnv, token)
	anchor := httptest.NewTLSServer(http.NotFoundHandler())
	cert := anchor.Certificate().Raw
	anchor.Close()
	must(os.WriteFile(cfg.MediaCAFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), 0600))
	var nodes [3]*Node
	var endpoints [3]*httptest.Server
	defer func() {
		cancel()
		for _, n := range nodes {
			if n != nil {
				n.Close()
			}
		}
		for _, ep := range endpoints {
			if ep != nil {
				ep.Close()
			}
		}
	}()
	for i := range endpoints {
		endpoints[i] = httptest.NewUnstartedServer(nil)
	}
	for i := range nodes {
		options := Options{Listen: "127.0.0.1:0", Token: token, Capacity: capacity, CAFile: cfg.MediaCAFile}
		if record {
			options.RecordDir = filepath.Join(t.TempDir(), "archive")
			options.RecordHeight = 360
			options.RecordFFmpeg = os.Getenv("TAYGA_TEST_FFMPEG")
			if i != 1 {
				options.RecordLiveReplica = true
				options.RecordSite = fmt.Sprintf("site-%d", i)
				options.RecordReplicaSite = fmt.Sprintf("site-%d", 2-i)
				options.RecordReplicaURL = "https://" + endpoints[2-i].Listener.Addr().String()
			}
		}
		n, err := Start(ctx, options)
		must(err)
		nodes[i] = n
		endpoints[i].Config.Handler = n
		endpoints[i].StartTLS()
		cfg.Nodes = append(cfg.Nodes, config.MeetingNodeConfig{URL: endpoints[i].URL, Capacity: capacity})
	}
	s, err := meetings.Start(ctx, cfg)
	must(err)
	defer s.Close()
	accounts := make([]meetings.Account, count)
	joins := make([]meetings.Join, count)
	for i := range accounts {
		accounts[i] = meetings.Account{TenantID: "bridge", UserID: fmt.Sprintf("user-%d", i)}
	}
	room, err := s.Create(accounts[0], meetings.CreateOptions{Title: "Distributed conference"})
	must(err)
	started := time.Now()
	progress := func(stage string, num int) {
		t.Helper()
		if count < 500 {
			return
		}
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		used := (stats.Sys - stats.HeapReleased) >> 20
		t.Logf("%s %d, elapsed %s, Go memory %d MiB", stage, num, time.Since(started).Round(time.Millisecond), used)
		if used > 1280 {
			t.Fatal("stopping bridge pilot at Go memory limit")
		}
	}
	for slot, a := range accounts {
		j, err := s.Join(a, room.ID)
		must(err)
		if j.Slot != slot || j.Room.StageSize != count || j.Session == "" {
			t.Fatalf("invalid join at slot %d", slot)
		}
		joins[slot] = j
	}
	var settings webrtc.SettingEngine
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	api, err := mediaAPI(settings)
	must(err)
	incoming := make(chan windowRTP, max(1024, 8*count))
	peers := make([]*windowPeer, count)
	defer func() {
		cancel()
		for _, p := range peers {
			if p != nil {
				_ = p.pc.GracefulClose()
			}
		}
	}()
	negotiate := func(slot int) {
		t.Helper()
		pc, err := api.NewPeerConnection(webrtc.Configuration{BundlePolicy: webrtc.BundlePolicyMaxBundle})
		must(err)
		p := &windowPeer{id: joins[slot].Session, slot: slot, windows: 6, pc: pc}
		peers[slot] = p
		for m, codec := range []webrtc.RTPCodecCapability{opus, vp8, vp8} {
			p.tracks[m], err = webrtc.NewTrackLocalStaticRTP(codec, trackNames[m], "publisher")
			must(err)
			_, err = pc.AddTransceiverFromTrack(p.tracks[m], webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
			must(err)
		}
		for i := range p.windows + 2 {
			kind := webrtc.RTPCodecTypeVideo
			if i == 0 {
				kind = webrtc.RTPCodecTypeAudio
			}
			_, err := pc.AddTransceiverFromKind(kind, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
			must(err)
		}
		pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
			key := windowTrack{slot, track.ID()}
			for {
				packet, _, err := track.ReadRTP()
				if err != nil {
					return
				}
				select {
				case incoming <- windowRTP{key, track.Codec().MimeType, packet}:
				case <-ctx.Done():
					return
				}
			}
		})
		offer, err := pc.CreateOffer(nil)
		must(err)
		gathered := webrtc.GatheringCompletePromise(pc)
		must(pc.SetLocalDescription(offer))
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-gathered:
		}
		answer, err := s.NegotiateWindows(ctx, accounts[slot], room.ID, p.id, pc.LocalDescription().SDP, p.windows)
		if err != nil {
			t.Fatalf("slot %d: negotiate %v", slot, err)
		}
		must(pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}))
	}
	for i := range peers {
		negotiate(i)
		if (i+1)%50 == 0 {
			progress("negotiated", i+1)
		}
	}
	selection := func(i int) meetings.SubscriptionSlots {
		if count == 500 {
			return meetings.SubscriptionSlots{(i + 1) % count, (i + 2) % count}
		}
		return meetings.SubscriptionSlots{(i + 1) % count, (i + count - 1) % count, (i + 2) % count}
	}
	syncSlot := func(slot int, reconnect bool) meetings.State {
		t.Helper()
		state, err := s.Sync(ctx, accounts[slot], room.ID, joins[slot].Session, meetings.StateRequest{
			MediaState: meetings.MediaState{Camera: true, Screen: true}, Subscriptions: selection(slot),
		})
		if err != nil || state.Reconnect != reconnect || state.Room.ID != room.ID {
			t.Fatalf("slot %d reconnect=%t, want %t: %v", slot, state.Reconnect, reconnect, err)
		}
		return state
	}
	// Each successful round requires fresh camera packets from each
	// selected source and screen share from the first at every destination.
	var seq uint16
	batch, interval := min(25, count), 35*time.Millisecond
	if count == 500 {
		interval = 10 * time.Millisecond
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	healthy := make([]*webrtc.PeerConnection, count)
	verify := func(phase int, evenNode int) {
		t.Helper()
		expected := make(map[windowTrack]int)
		if phase == 2 {
			// While the other partition is still offline, prove that local
			// forwarding between healthy clients has never needed new SDP.
			expected[windowTrack{1, fmt.Sprintf("slot-%d-camera", len(selection(1))-1)}] = 3
		} else {
			var state meetings.State
			for slot := range accounts {
				state = syncSlot(slot, false)
				for lane, source := range selection(slot) {
					expected[windowTrack{slot, fmt.Sprintf("slot-%d-camera", lane)}] = source
					if lane == 0 {
						expected[windowTrack{slot, "slot-0-screen"}] = source
					}
				}
			}
			if len(state.Participants) != count || state.Room.Participants != count {
				t.Fatalf("phase %d: %d participants", phase, len(state.Participants))
			}
			for slot, p := range state.Participants {
				if p.Slot != slot || p.ID != joins[slot].Session {
					t.Fatalf("phase %d: identity changed at %d", phase, slot)
				}
			}
		}
		waiting := len(expected)
		seen := map[windowTrack]uint16{}
		next := 0
		for waiting > 0 {
			select {
			case <-ctx.Done():
				t.Fatalf("phase %d: %d/%d streams missing", phase, waiting, len(expected))
			case <-tick.C:
				if next == 0 {
					seq++
				}
				end := min(next+batch, count)
				for i := next; i < end; i++ {
					if phase == 2 && i != 3 {
						continue
					}
					p := peers[i]
					for m, frame := range []string{windowCamera, windowScreen} {
						// 15-bit PictureID: 9-bit slot, 2-bit phase, 4-bit
						// sequence. Neither the SSRC nor RTP sequence survives relay.
						id := uint16(i)<<6 | uint16(phase)<<4 | seq&15
						payload := append([]byte{0x90, 0x80, 0x80 | byte(id>>8), byte(id)}, frame...)
						step := uint32(interval.Milliseconds()) * 90 * uint32((count+batch-1)/batch)
						must(p.tracks[cameraMedia+m].WriteRTP(&rtp.Packet{
							Header: rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: uint32(seq) * step, Marker: true}, Payload: payload,
						}))
					}
				}
				if phase != 2 {
					next = end % count
				}
			case msg := <-incoming:
				var desc codecs.VP8Packet
				frame, err := desc.Unmarshal(msg.packet.Payload)
				must(err)
				if int(desc.PictureID>>4&3) != phase {
					continue
				}
				source, ok := expected[msg.key]
				if phase == 2 && !ok {
					continue
				}
				want := windowCamera
				if msg.key.id == "slot-0-screen" {
					want = windowScreen
				}
				if !ok || int(desc.PictureID>>6) != source || msg.codec != webrtc.MimeTypeVP8 || string(frame) != want {
					t.Fatalf("phase %d: wrong source/track %v, got %d expected %d", phase, msg.key, desc.PictureID>>6, source)
				}
				first := seen[msg.key]
				if first == 0 {
					seen[msg.key] = desc.PictureID
				} else if first != 65535 && first != desc.PictureID {
					seen[msg.key] = 65535
					waiting--
				}
			}
		}
		for i, n := range nodes {
			n.mu.Lock()
			local := n.rooms[room.ID]
			active := make(map[int]*webrtc.PeerConnection)
			if local != nil {
				for id, p := range local.peers {
					if p.slot >= 0 && p.slot < count && joins[p.slot].Session == id {
						active[p.slot] = p.pc
					}
				}
			}
			total := n.peers
			n.mu.Unlock()
			want := 0
			for slot := range peers {
				if slot%2 == 0 && i == evenNode || slot%2 == 1 && i == 1 {
					want++
					pc := active[slot]
					if pc == nil || pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
						t.Fatalf("phase %d: slot %d missing on node %d", phase, slot, i)
					}
					if i == 1 {
						if phase != 1 && healthy[slot] != pc {
							t.Fatalf("healthy connection %d was replaced", slot)
						}
						healthy[slot] = pc
					}
				}
			}
			if total != want || len(active) != want {
				t.Fatalf("phase %d: node %d local peers %d, want %d", phase, i, total, want)
			}
		}
		if phase == 2 {
			t.Logf("during outage: slot 3 reached slot 1 through SFU 1 before any new SDP, %d original transports retained", count/2)
		} else {
			t.Logf("phase %d: %d fresh VP8 streams verified, %d even slots on SFU %d, %d odd slots on SFU 1", phase, len(expected), (count+1)/2, evenNode, count/2)
		}
		progress("completed phase", phase)
	}
	verify(1, 0)
	var first meetings.State
	if record {
		first = syncSlot(0, false)
		other := syncSlot(1, false)
		if !first.Recording || !first.RecordingAutomatic || first.RecordingPart != 1 || first.RecordingID == "" || !other.Recording || other.RecordingID != "" || other.CanRecord {
			t.Fatal("automatic recording or public indicator missing")
		}
		until := time.Now().Add(6 * time.Second)
		for nodes[0].live.confirmed.Load() < 1 && time.Now().Before(until) {
			time.Sleep(15 * time.Millisecond)
		}
		if nodes[0].live.confirmed.Load() == 0 {
			t.Fatal("no remote checkpoint", nodes[0].live.retries.Load())
		}
		livePath := filepath.Join(nodes[2].live.dir, first.RecordingID)
		if _, err := os.Stat(filepath.Join(livePath, completeMarker)); !os.IsNotExist(err) {
			t.Fatal("active part visible")
		}
		if _, err := os.Stat(filepath.Join(livePath, checkpointName)); err != nil {
			t.Fatal(err)
		}
		t.Log("standby confirmed live capture before failure, no finished file exposed")
	}
	if time.Since(started) >= 30*time.Second {
		t.Fatal("initial setup exceeded one 30s participant lease")
	}
	failed := time.Now()
	// Simulate the outage before the first encoder has finished its work.
	if record {
		nodes[0].cancel()
		<-nodes[0].done
	} else {
		nodes[0].Close()
	}
	for slot := range peers {
		syncSlot(slot, slot%2 == 0)
	}
	verify(2, -1)
	for slot := 0; slot < count; slot += 2 {
		_ = peers[slot].pc.GracefulClose()
		peers[slot] = nil
	}
	if count == 500 {
		runtime.GC()
	}
	for slot := 0; slot < count; slot += 2 {
		negotiate(slot)
		if (slot/2+1)%50 == 0 {
			progress("renegotiated", slot/2+1)
		}
	}
	verify(3, 2)
	if record {
		second := syncSlot(0, false)
		if !second.Recording || !second.RecordingAutomatic || second.RecordingPart != 2 || second.RecordingID == first.RecordingID || second.RecordingID == "" {
			t.Fatal("did not resume after media failure")
		}
		st, err := s.Sync(ctx, accounts[0], room.ID, joins[0].Session, meetings.StateRequest{RecordingAction: "stop"})
		must(err)
		for st.RecordingStatus == "processing" && ctx.Err() == nil {
			time.Sleep(50 * time.Millisecond)
			st = syncSlot(0, false)
		}
		if st.RecordingStatus != "ready" || st.Recording || syncSlot(0, false).Recording {
			t.Fatalf("explicit stop: %s", st.RecordingStatus)
		}
		nodes[0].Close()
		// Simulate loss of the original volume. Verify recovery only from the
		// raw prefix acknowledged during the meeting, before peers reconnected.
		must(os.Rename(nodes[0].recorder.dir, nodes[0].recorder.dir+"-offline"))
		salvaged := filepath.Join(nodes[2].live.dir, first.RecordingID)
		until := time.Now().Add(10 * time.Second)
		for time.Now().Before(until) {
			if _, e := os.Stat(filepath.Join(salvaged, completeMarker)); e == nil {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		for idx, id := range []string{first.RecordingID, second.RecordingID} {
			base := filepath.Join(nodes[2].recorder.dir, id)
			if idx == 0 {
				base = salvaged
			}
			data, e := os.ReadFile(filepath.Join(base, "manifest.json"))
			must(e)
			var m archiveManifest
			must(json.Unmarshal(data, &m))
			if m.Recovered != (idx == 0) || m.ID != id || m.GroupID != first.RecordingID || m.Part != idx+1 || !m.Automatic || m.State != "ready" || m.VideoTracks < 2 || m.Scope != meetingmedia.ArchiveScope("bridge", "user-0", room.ID) {
				t.Fatalf("wrong archive: %+v", m)
			}
			output, err := exec.CommandContext(ctx, os.Getenv("TAYGA_TEST_FFMPEG"), "-loglevel", "error", "-i", filepath.Join(base, "conference.mp4"), "-map", "0:v:0", "-map", "0:a:0", "-f", "null", "-").CombinedOutput()
			if err != nil {
				t.Fatalf("part %d: %s", m.Part, output)
			}
			t.Logf("automatic recording, same group, part %d on SFU 2: %d video tracks, %d ms, recovered=%v, MP4 decoded", m.Part, m.VideoTracks, m.DurationMS, m.Recovered)
		}
		get := func(suffix, owner string) *http.Response {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, endpoints[2].URL+meetingmedia.Path+room.ID+"/recordings"+suffix, nil)
			must(err)
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set(meetingmedia.ArchiveScopeHeader, meetingmedia.ArchiveScope("bridge", owner, room.ID))
			if suffix != "" {
				req.Header.Set("Range", "bytes=0-15")
			}
			resp, err := endpoints[2].Client().Do(req)
			must(err)
			return resp
		}
		index := get("", "user-0")
		var list meetingmedia.ArchiveList
		must(json.NewDecoder(index.Body).Decode(&list))
		index.Body.Close()
		if index.StatusCode != 200 || list.Partial || len(list.Recordings) != 2 {
			t.Fatal("missing standby part", index.StatusCode, list)
		}
		for _, part := range list.Recordings {
			if !part.Valid() || part.Salvaged != (part.ID == first.RecordingID) {
				t.Fatal("invalid recovery flag", part)
			}
		}
		suffix := "/" + first.RecordingID + "/conference.mp4"
		for _, owner := range []string{"user-0", "user-1"} {
			resp := get(suffix, owner)
			resp.Body.Close()
			if owner == "user-0" && (resp.StatusCode != 206 || resp.ContentLength != 16 || resp.Header.Get(meetingmedia.ArchiveRecoveryHeader) != "1") || owner == "user-1" && resp.StatusCode != 404 {
				t.Fatal("standby archive permissions", owner, resp.StatusCode)
			}
		}
		t.Log("standby serves both parts, organizer range 206, participant 404")
		return
	}
	if time.Since(failed) >= 30*time.Second {
		t.Fatal("standby recovery exceeded one 30s participant lease")
	}
	t.Logf("restored %d sessions on standby, retained %d original connections, elapsed %s", (count+1)/2, count/2, time.Since(failed).Round(time.Millisecond))
}
