// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"bytes"
	"context"
	"encoding/pem"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pion/ice/v4"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/meetingmedia"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

// Opt-in, local-only SFU pilot. Even a small run uses the 500-slot SDP format.
// Each participant subscribes to the next TAYGA_MEETING_LARGE_FANOUT (default
// one) publishers in a ring. Check the source of each track independently. With
// TAYGA_MEETING_LARGE_RECOVERY=1 a second SFU takes over after the first stops.
// TAYGA_MEETING_LARGE_CLUSTER=1 additionally runs each command through PostgreSQL.
func TestLargeMeetingSubscriptionsPilot(t *testing.T) {
	value := os.Getenv("TAYGA_MEETING_LARGE_PILOT")
	if value == "" {
		t.Skip("set TAYGA_MEETING_LARGE_PILOT=2..500 for loopback WebRTC")
	}
	count, err := strconv.Atoi(value)
	if err != nil || count < 2 || count > meetingmedia.MaxStageSize {
		t.Fatalf("TAYGA_MEETING_LARGE_PILOT must be in [2, %d]", meetingmedia.MaxStageSize)
	}
	fanout := 1
	if value := os.Getenv("TAYGA_MEETING_LARGE_FANOUT"); value != "" {
		fanout, err = strconv.Atoi(value)
		if err != nil || fanout < 1 || fanout > meetingmedia.SubscriptionSize || fanout >= count {
			t.Fatalf("TAYGA_MEETING_LARGE_FANOUT must be in [1, %d] and smaller than the participant count", meetingmedia.SubscriptionSize)
		}
	}
	recovery := os.Getenv("TAYGA_MEETING_LARGE_RECOVERY") == "1"
	nodes := 1
	if recovery {
		nodes++
	}
	const token = "local-large-meeting-pilot-token-for-test"
	cfg := config.MeetingsConfig{
		RoomCapacity: meetingmedia.MaxStageSize, MediaTokenEnv: "TAYGA_MEETING_PILOT_TOKEN",
		MediaCAFile: filepath.Join(t.TempDir(), "ca.pem"),
	}
	t.Setenv(cfg.MediaTokenEnv, token)
	var trusted []byte
	var media []*Node
	var clients []meetingmedia.Client
	for range nodes {
		node, err := Start(t.Context(), Options{Listen: "127.0.0.1:0", Token: token, Capacity: cfg.RoomCapacity})
		if err != nil {
			t.Fatal(err)
		}
		defer node.Close()
		media = append(media, node)
		server := httptest.NewTLSServer(node)
		defer server.Close()
		trusted = append(trusted, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})...)
		cfg.Nodes = append(cfg.Nodes, config.MeetingNodeConfig{URL: server.URL, Capacity: cfg.RoomCapacity})
		clients = append(clients, meetingmedia.Client{Origin: server.URL, Token: token, HTTP: server.Client()})
	}
	if err := os.WriteFile(cfg.MediaCAFile, trusted, 0600); err != nil {
		t.Fatal(err)
	}
	svc, err := meetings.Start(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	var settings webrtc.SettingEngine
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	api, err := mediaAPI(settings)
	if err != nil {
		t.Fatal(err)
	}

	p := pilotRoom{svc: svc, api: api, members: make([]pilotMember, count), fanout: fanout}
	for i := range p.members {
		p.members[i].account = meetings.Account{TenantID: "pilot", UserID: fmt.Sprintf("user-%d", i)}
	}
	owner := p.members[0].account
	opts := meetings.CreateOptions{Title: "Loopback pilot"}
	if os.Getenv("TAYGA_MEETING_LARGE_CLUSTER") == "1" {
		p.createClusterRoom(t, owner, opts)
	} else {
		room, err := svc.Create(owner, opts)
		if err != nil {
			t.Fatal(err)
		}
		p.id = room.ID
	}
	started := time.Now()
	setup, stop := context.WithTimeout(t.Context(), 30*time.Second)
	defer stop()
	for i := range p.members {
		join, err := pilotCommand(setup, &p, func(s *meetings.Service) (meetings.Join, error) {
			return s.Join(p.members[i].account, p.id)
		})
		if err != nil || join.Slot != i || join.Room.StageSize != cfg.RoomCapacity || join.Session == "" {
			t.Fatalf("join %d got slot %d, stage %d, err %v", i, join.Slot, join.Room.StageSize, err)
		}
		p.members[i].session = join.Session
	}
	t.Logf("%d joins in %s, clustered=%t", count, time.Since(started).Round(time.Millisecond), p.commands != nil)
	if !recovery {
		p.run(t, clients[0], started, nil)
		return
	}
	// Shared capacity may choose either SFU. Identify the actual reservation
	// before sending offers so the test always stops the serving node.
	active := 0
	if p.commands != nil {
		view, err := svc.InspectMedia(setup, p.directory.DB, owner.TenantID, p.id)
		if err != nil || len(view.Nodes) != 1 || view.Nodes[0].Reserved != count {
			t.Fatalf("stage reservation: %+v, %v", view, err)
		}
		if view.Nodes[0].Origin == clients[1].Origin {
			active = 1
		} else if view.Nodes[0].Origin != clients[0].Origin {
			t.Fatal("reserved stage on unknown SFU")
		}
	}
	standby, err := clients[1-active].Health(setup)
	if err != nil || !standby.Ready || standby.Peers != 0 {
		t.Fatalf("unexpected standby before failover: %+v, %v", standby, err)
	}
	var failedAt time.Time
	p.run(t, clients[active], started, func() {
		t.Logf("injecting SFU failure with %d active clients", count)
		failedAt = time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		media[active].Close()
		for i := range p.members {
			p.sync(t, ctx, i, true)
		}
		t.Logf("primary SFU stopped, all %d sessions told to reconnect in %s", count, time.Since(failedAt).Round(time.Millisecond))
	})
	// The first round has closed every old client. Reclaim those connections
	// before allocating a second set, with fresh tracks and a new receipt channel.
	runtime.GC()
	p.run(t, clients[1-active], failedAt, nil)
	t.Logf("standby restored %d unchanged sessions and slots within the 30s member lease", count)
}

type pilotRoom struct {
	id        string
	svc       *meetings.Service
	api       *webrtc.API
	members   []pilotMember
	fanout    int
	directory *cluster.Directory
	commands  *meetings.ClusterRooms
	route     meetings.CommandRoute
}

type pilotMember struct {
	account meetings.Account
	session string
}

func (p *pilotRoom) createClusterRoom(t *testing.T, owner meetings.Account, opts meetings.CreateOptions) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	st, _ := postgresfixture.Open(t)
	d := &cluster.Directory{DB: st.DB(), Timeout: time.Minute}
	must(d.Init(ctx))
	coord := cluster.Node{ID: "pilot", Incarnation: uuid.NewString(), URL: "https://coord.invalid", Capacity: 1, State: "starting"}
	must(d.Register(ctx, coord))
	must(d.RegisterCoordinator(ctx, coord, "site-a", 1))
	must(d.Activate(ctx, coord.ID, coord.Incarnation))
	p.id = uuid.NewString()
	target := cluster.MeetingTarget{TenantID: owner.TenantID, RoomID: p.id, OwnerID: owner.UserID, Create: true}
	route, err := d.ResolveMeeting(ctx, target)
	must(err)
	p.directory = d
	p.route = meetings.CommandRoute{Tenant: owner.TenantID, Room: p.id, Node: route.NodeID, Incarnation: route.Incarnation, Generation: route.Generation}
	p.commands = p.svc.ClusterRooms(d.DB, d.Timeout, false, meetingmedia.MaxStageSize, nil)
	_, err = pilotCommand(ctx, p, func(s *meetings.Service) (meetings.Room, error) {
		return s.EnsureRoom(owner, p.id, opts)
	})
	must(err)
}

func pilotCommand[T any](ctx context.Context, p *pilotRoom, call func(*meetings.Service) (T, error)) (T, error) {
	if p.commands == nil {
		return call(p.svc)
	}
	var result T
	var opErr error
	if err := p.commands.Run(ctx, p.route, "", func(s *meetings.Service) {
		result, opErr = call(s)
	}); err != nil {
		return result, err
	}
	return result, opErr
}

func (p *pilotRoom) sync(t *testing.T, ctx context.Context, slot int, reconnect bool) meetings.State {
	t.Helper()
	member := p.members[slot]
	slots := make([]int, p.fanout)
	for lane := range slots {
		slots[lane] = (slot + lane + 1) % len(p.members)
	}
	state, err := pilotCommand(ctx, p, func(s *meetings.Service) (meetings.State, error) {
		return s.Sync(ctx, member.account, p.id, member.session, meetings.StateRequest{
			MediaState:    meetings.MediaState{Mic: true, Camera: true},
			Subscriptions: slots,
		})
	})
	if err != nil || state.Room.ID != p.id || state.Reconnect != reconnect {
		t.Fatalf("sync slot %d: reconnect=%t, want %t, err %v", slot, state.Reconnect, reconnect, err)
	}
	return state
}

func (p *pilotRoom) run(t *testing.T, client meetingmedia.Client, start time.Time, failover func()) {
	t.Helper()
	ctx, cancel := context.WithDeadline(t.Context(), start.Add(30*time.Second))
	defer cancel()
	count := len(p.members)
	pairs := count * p.fanout
	results := make(chan pilotReceipt, 2*pairs)
	peers := make([]*pilotPeer, count)
	for slot := range peers {
		pc, err := p.api.NewPeerConnection(webrtc.Configuration{BundlePolicy: webrtc.BundlePolicyMaxBundle})
		if err != nil {
			t.Fatal(err)
		}
		// Keep every client live through the health check and any injected
		// failure. Close all of them before returning or starting a new round.
		defer pc.GracefulClose()
		peers[slot] = p.connect(t, ctx, pc, slot, results)
		if (slot+1)%50 == 0 || slot+1 == count {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			used := (m.Sys - m.HeapReleased) >> 20
			t.Logf("negotiated %d/%d in %s, Go memory %d MiB", slot+1, count, time.Since(start).Round(time.Millisecond), used)
			if used > 2048 {
				t.Fatal("stopping loopback pilot at 2 GiB Go memory guard")
			}
		}
	}
	var state meetings.State
	for slot := range peers {
		state = p.sync(t, ctx, slot, false)
	}
	t.Logf("all %d subscriptions (%d per client) active in %s", pairs, p.fanout, time.Since(start).Round(time.Millisecond))
	if len(state.Participants) != count || state.Room.Participants != count {
		t.Fatalf("room has %d participants, %d ready, want %d", len(state.Participants), state.Room.Participants, count)
	}
	for i, member := range state.Participants {
		if member.Slot != i || member.ID != p.members[i].session || !member.Mic || !member.Camera {
			t.Fatalf("session, slot or media state mismatch at slot %d", i)
		}
	}

	// Spread writes across a quarter second instead of bursting 1000 packets
	// at the SFU's single UDP socket. Retry missing streams until the deadline.
	const batch = 25
	ticker := time.NewTicker(250 * time.Millisecond / time.Duration((count+batch-1)/batch))
	defer ticker.Stop()
	deadline, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	// Each (receiver, output lane, medium) needs its own positive receipt.
	// A publisher can stop only after all of its subscribers have verified it.
	seen := make([][meetingmedia.SubscriptionSize][2]bool, count)
	pending := make([][2]int, count)
	for source := range pending {
		pending[source] = [2]int{p.fanout, p.fanout}
	}
	streams := 0
	next := 0
	var seq uint16
	for streams < 2*pairs {
		select {
		case <-deadline.Done():
			t.Fatalf("only %d/%d verified RTP streams: %v", streams, 2*pairs, deadline.Err())
		case result := <-results:
			if result.err != nil {
				t.Fatalf("receiver %d: %v", result.slot, result.err)
			}
			if seen[result.slot][result.lane][result.medium] {
				t.Fatalf("duplicate %s at receiver %d lane %d", trackNames[result.medium], result.slot, result.lane)
			}
			seen[result.slot][result.lane][result.medium] = true
			source := (result.slot + result.lane + 1) % count
			pending[source][result.medium]--
			streams++
		case <-ticker.C:
			if next == 0 {
				seq++
			}
			end := min(next+batch, count)
			for source := next; source < end; source++ {
				for medium, remaining := range pending[source] {
					if remaining == 0 {
						continue
					}
					track := peers[source].tracks[medium]
					packet := &rtp.Packet{
						Header:  rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: uint32(seq) * track.Codec().ClockRate / 4, Marker: true},
						Payload: pilotMarker(source, medium),
					}
					if err := track.WriteRTP(packet); err != nil {
						t.Fatalf("sender %d: %v", source, err)
					}
				}
			}
			next = end % count
		}
	}
	for slot, peer := range peers {
		if state := peer.pc.ConnectionState(); state != webrtc.PeerConnectionStateConnected {
			t.Fatalf("client %d is %s after RTP", slot, state)
		}
	}
	health, err := client.Health(ctx)
	if err != nil || !health.Ready || health.Rooms != 1 || health.Peers != count {
		t.Fatalf("SFU health after RTP: %+v, %v", health, err)
	}
	if p.commands != nil {
		view, err := p.svc.InspectMedia(ctx, p.directory.DB, p.route.Tenant, p.id)
		if err != nil || view.Status != "ok" || len(view.Nodes) != 1 || view.Nodes[0].Origin != client.Origin || view.Nodes[0].Matched != count {
			t.Fatalf("SFU inventory after RTP: %+v, %v", view, err)
		}
		t.Logf("cluster inventory verified %d sessions at revision %d", count, view.Revision)
	}
	t.Logf("one loopback SFU, one room, %d connected clients, ring subscription: %d Opus + %d VP8 camera streams, %d source-verified synthetic RTP packets in %s",
		count, pairs, pairs, streams*pilotPackets, time.Since(start).Round(time.Millisecond))
	if failover != nil {
		failover()
	}
}

type pilotPeer struct {
	pc     *webrtc.PeerConnection
	tracks [mediaCount]*webrtc.TrackLocalStaticRTP
}

func (p *pilotRoom) connect(t *testing.T, ctx context.Context, pc *webrtc.PeerConnection, slot int, results chan<- pilotReceipt) *pilotPeer {
	t.Helper()
	peer := &pilotPeer{pc: pc}
	for medium, codec := range []webrtc.RTPCodecCapability{opus, vp8, vp8} {
		track, err := webrtc.NewTrackLocalStaticRTP(codec, trackNames[medium], "pilot")
		if err != nil {
			t.Fatal(err)
		}
		peer.tracks[medium] = track
		if _, err := pc.AddTransceiverFromTrack(track, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly}); err != nil {
			t.Fatal(err)
		}
	}
	for range meetingmedia.SubscriptionSize {
		for _, kind := range mediaKinds {
			if _, err := pc.AddTransceiverFromKind(kind, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
				t.Fatal(err)
			}
		}
	}
	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		lane, medium, err := p.verifyPilotTrack(track, slot)
		select {
		case results <- pilotReceipt{slot, lane, medium, err}:
		case <-ctx.Done():
		}
	})
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	ready := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-ready:
	}
	member := p.members[slot]
	answer, err := pilotCommand(ctx, p, func(s *meetings.Service) (string, error) {
		return s.Negotiate(ctx, member.account, p.id, member.session, pc.LocalDescription().SDP)
	})
	if err != nil {
		t.Fatalf("offer slot %d: %v", slot, err)
	}
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	return peer
}

const pilotPackets = 3

type pilotReceipt struct {
	slot, lane, medium int
	err                error
}

func pilotMarker(source, medium int) []byte {
	return []byte{0x10, byte(medium), byte(source >> 8), byte(source)}
}

func (p *pilotRoom) verifyPilotTrack(track *webrtc.TrackRemote, receiver int) (int, int, error) {
	medium := audioMedia
	switch track.Codec().MimeType {
	case webrtc.MimeTypeOpus:
	case webrtc.MimeTypeVP8:
		medium = cameraMedia
	default:
		return 0, 0, fmt.Errorf("unexpected track %q with codec %q", track.ID(), track.Codec().MimeType)
	}
	lane := 0
	for lane < p.fanout && track.ID() != fmt.Sprintf("slot-%d-%s", lane, trackNames[medium]) {
		lane++
	}
	if lane == p.fanout {
		return 0, 0, fmt.Errorf("unexpected track %q with codec %q", track.ID(), track.Codec().MimeType)
	}
	source := (receiver + lane + 1) % len(p.members)
	want := pilotMarker(source, medium)
	unique := make(map[uint16]bool, pilotPackets)
	for len(unique) < pilotPackets {
		packet, _, err := track.ReadRTP()
		if err != nil {
			return 0, 0, err
		}
		if !bytes.Equal(packet.Payload, want) {
			return 0, 0, fmt.Errorf("%s got %x, expected marker %x for sender %d", track.ID(), packet.Payload, want, source)
		}
		unique[packet.SequenceNumber] = true
	}
	return lane, medium, nil
}
