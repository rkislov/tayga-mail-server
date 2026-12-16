// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/meetingmedia"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

// Two real Pion connections to one surviving SFU. Only signaling ownership
// changes. All media is synthetic RTP on loopback, without capture devices.
func TestClusterMeetingLiveSFU(t *testing.T) {
	if os.Getenv("TAYGA_TEST_MEETING_MEDIA") != "1" {
		t.Skip("set TAYGA_TEST_MEETING_MEDIA=1 for the loopback SFU handover test")
	}
	st, _ := postgresfixture.Open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	d := &cluster.Directory{DB: st.DB(), Timeout: time.Minute}
	must(d.Init(ctx))
	const token = "private-meeting-sfu-test-token-123456"
	const size = meetingmedia.WebinarStageSize
	sfu, err := Start(ctx, Options{Listen: "127.0.0.1:0", Token: token, Capacity: size})
	must(err)
	t.Cleanup(sfu.Close)
	var active atomic.Pointer[Node]
	active.Store(sfu)
	var offers atomic.Int32
	var loseAck atomic.Bool
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			offers.Add(1)
		}
		if r.Method == http.MethodPut && r.Header.Get(meetingmedia.GenerationHeader) == "3" && loseAck.Swap(false) {
			// Apply the new floor, then lose the acknowledgement on the wire.
			rr := httptest.NewRecorder()
			active.Load().ServeHTTP(rr, r)
			if rr.Code != http.StatusNoContent || rr.Header().Get(meetingmedia.GenerationHeader) != "3" {
				t.Error("SFU did not accept the planned generation")
			}
			w.WriteHeader(rr.Code)
			return
		}
		active.Load().ServeHTTP(w, r)
	}))
	t.Cleanup(api.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	must(os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw}), 0600))
	cfg := config.MeetingsConfig{MediaTokenEnv: "TAYGA_CLUSTER_MEDIA_TEST_TOKEN", MediaCAFile: ca, Nodes: []config.MeetingNodeConfig{{URL: api.URL, Capacity: size}}}
	t.Setenv(cfg.MediaTokenEnv, token)
	start := func(name string) (*meetings.Service, cluster.Node) {
		t.Helper()
		s, err := meetings.Start(ctx, cfg)
		must(err)
		t.Cleanup(s.Close)
		n := cluster.Node{ID: name, Incarnation: uuid.NewString(), URL: "https://" + name + ".invalid", Capacity: 1, State: "starting"}
		must(d.Register(ctx, n))
		must(d.RegisterCoordinator(ctx, n, name, 1))
		must(d.Activate(ctx, n.ID, n.Incarnation))
		return s, n
	}
	first, a := start("primary")
	target := cluster.MeetingTarget{TenantID: "org", RoomID: uuid.NewString(), OwnerID: "host", Create: true}
	route, err := d.ResolveMeeting(ctx, target)
	must(err)
	commands := first.ClusterRooms(d.DB, d.Timeout, false, 0, nil)
	run := func(fn func(*meetings.Service) error) {
		t.Helper()
		claim := meetings.CommandRoute{Tenant: target.TenantID, Room: target.RoomID, Node: route.NodeID, Incarnation: route.Incarnation, Generation: route.Generation}
		var opErr error
		must(commands.Run(ctx, claim, "", func(one *meetings.Service) { opErr = fn(one) }))
		must(opErr)
	}
	accounts := [2]meetings.Account{{TenantID: "org", UserID: "host"}, {TenantID: "org", UserID: "other"}}
	var joins [2]meetings.Join
	var clients [2]*clusterRTPPeer
	received := make(chan clusterArrival, 8192)
	for i, account := range accounts {
		run(func(one *meetings.Service) error {
			_, err := one.EnsureRoom(accounts[0], target.RoomID, meetings.CreateOptions{Title: "Loopback"})
			if err != nil {
				return err
			}
			joins[i], err = one.Join(account, target.RoomID)
			return err
		})
		if joins[i].Slot != i || joins[i].Room.StageSize != size {
			t.Fatal("incorrect slot reservation")
		}
		clients[i] = newClusterRTPPeer(t, ctx, joins[i], received)
		var answer string
		run(func(one *meetings.Service) error {
			var err error
			answer, err = one.Negotiate(ctx, account, target.RoomID, joins[i].Session, clients[i].pc.LocalDescription().SDP)
			return err
		})
		must(clients[i].pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}))
	}

	verifyState := func() {
		t.Helper()
		for i, account := range accounts {
			var state meetings.State
			run(func(one *meetings.Service) error {
				var err error
				state, err = one.State(ctx, account, target.RoomID, joins[i].Session, meetings.MediaState{Mic: true, Camera: true, Screen: true})
				return err
			})
			if state.Room.Participants != 2 || len(state.Participants) != 2 {
				t.Fatal("lost ready participant")
			}
			for j, p := range state.Participants {
				if p.ID != joins[j].Session || p.Slot != j || route.Generation >= 2 && (!p.Mic || !p.Camera || !p.Screen) {
					t.Fatalf("session, seat or media flags changed for participant %d", j)
				}
			}
		}
	}
	verifyState()
	var stream clusterStream
	streamCtx, stopStream := context.WithCancel(ctx)
	end := make(chan error, 1)
	go func() { end <- stream.send(streamCtx, clients) }()
	defer func() {
		stopStream()
		if err := <-end; err != nil && !t.Failed() {
			t.Error(err)
		}
	}()
	stream.check(t, ctx, received, 1)
	spare, b := start("spare")
	// Use a short real timeout for this fixture. No heartbeat timestamp
	// is backdated. Only the stopped instance can receive a test proof.
	d.Timeout = 3 * time.Second
	must(d.Heartbeat(ctx, a.ID, a.Incarnation))
	started := time.Now()
	first.Close()
	limited, stop := context.WithCancel(ctx)
	asked := make(chan struct{}, 1)
	allow := make(chan struct{})
	done := make(chan error, 1)
	worker := cluster.RecoveryWorker{Directory: d, Self: b.ID, Meetings: true, Interval: 100 * time.Millisecond,
		Fencer: mediaProof(func(call context.Context, req cluster.FenceRequest) (cluster.FenceProof, error) {
			if req.Node.ID != a.ID || req.Node.Incarnation != a.Incarnation {
				return cluster.FenceProof{}, errors.New("unexpected fence target")
			}
			select {
			case asked <- struct{}{}:
			case <-call.Done():
				return cluster.FenceProof{}, call.Err()
			}
			select {
			case <-allow:
			case <-call.Done():
				return cluster.FenceProof{}, call.Err()
			}
			return cluster.FenceProof{Attempt: req.Attempt, NodeID: a.ID, Incarnation: a.Incarnation, PoweredOff: true, Evidence: "local service closed"}, nil
		})}
	go func() { done <- worker.Run(limited) }()
	defer func() { stop(); <-done }()
	wait := time.NewTicker(100 * time.Millisecond)
	defer wait.Stop()
waitForProof:
	for {
		select {
		case <-asked:
			break waitForProof
		case <-wait.C:
			must(d.Heartbeat(ctx, b.ID, b.Incarnation))
		case <-ctx.Done():
			t.Fatal("no fence attempt")
		}
	}
	detection := time.Since(started)
	target.Create, target.Resume = false, true
	if _, err := d.ResolveMeeting(ctx, target); !errors.Is(err, cluster.ErrUnavailable) {
		t.Fatalf("takeover without isolation: %v", err)
	}
	stream.check(t, ctx, received, 2)
	close(allow)
	for {
		var gen int
		must(d.DB.QueryRowContext(ctx, `SELECT generation FROM dynamic_cluster_meetings WHERE tenant_id=$1 AND room_id=$2`, target.TenantID, target.RoomID).Scan(&gen))
		if gen == 2 {
			break
		}
		select {
		case <-wait.C:
			must(d.Heartbeat(ctx, b.ID, b.Incarnation))
		case <-ctx.Done():
			t.Fatal("no automatic takeover")
		}
	}
	stop()
	commands = spare.ClusterRooms(d.DB, d.Timeout, false, 0, nil)
	must(commands.Sweep(ctx, b.ID, b.Incarnation))
	route, err = d.ResolveMeeting(ctx, target)
	must(err)
	if route.NodeID != b.ID || route.Generation != 2 {
		t.Fatal("missing replacement assignment")
	}
	stale := meetingmedia.Client{Origin: api.URL, HTTP: api.Client(), Token: token, Generation: 1, Incarnation: a.Incarnation}
	for _, generation := range []int64{1, 2} {
		stale.Generation = generation
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			if e := stale.Call(ctx, method, target.RoomID+"/peers/"+joins[0].Session, nil, nil); !errors.Is(e, meetingmedia.ErrGeneration) {
				t.Fatalf("stale %s generation %d: %v", method, stale.Generation, e)
			}
		}
	}
	verifyState()
	recovered := time.Since(started)
	stream.check(t, ctx, received, 3)
	t.Logf("real 3s timeout: detection %s, control verified %s after stop; stale renewals and deletes rejected", detection.Round(time.Millisecond), recovered.Round(time.Millisecond))
	// Planned replacement while the outgoing process and SFU stay alive.
	next, c := start("next")
	must(d.Heartbeat(ctx, b.ID, b.Incarnation))
	must(d.Drain(ctx, b.ID, b.Incarnation))
	report, err := d.ReassignMeetings(ctx, 1)
	must(err)
	if report.Transferred != 1 {
		t.Fatalf("planned handover %+v", report)
	}
	commands = next.ClusterRooms(d.DB, d.Timeout, false, 0, nil)
	checkPending := func(want int) {
		t.Helper()
		pool, err := d.Coordinators(ctx)
		must(err)
		for _, node := range pool {
			if node.NodeID == c.ID && node.Rooms == 1 && node.Pending == want {
				return
			}
		}
		t.Fatalf("expected %d pending handovers on new owner", want)
	}
	loseAck.Store(true)
	if e := commands.Sweep(ctx, c.ID, c.Incarnation); !errors.Is(e, meetingmedia.ErrGeneration) {
		t.Fatalf("handover without acknowledgement: %v", e)
	}
	checkPending(1)
	pending, err := next.InspectMedia(ctx, d.DB, target.TenantID, target.RoomID)
	must(err)
	if pending.Status != "handover_pending" || len(pending.Nodes) != 0 {
		t.Fatalf("inventory without acknowledgement: %+v", pending)
	}
	must(commands.Sweep(ctx, c.ID, c.Incarnation))
	checkPending(0)
	t.Log("lost SFU acknowledgement kept handover pending; retry accepted the same generation")
	route, err = d.ResolveMeeting(ctx, target)
	must(err)
	if route.NodeID != c.ID || route.Generation != 3 {
		t.Fatal("planned transfer did not advance to third generation")
	}
	verifyState()
	stream.check(t, ctx, received, 4)
	t.Logf("6 synthetic RTP tracks, 30ms send interval; maximum observed inter-arrival gap %s over %d packets", stream.gap.Round(time.Microsecond), stream.packets)
	var seats, ready int
	must(d.DB.QueryRowContext(ctx, `SELECT slots,ready FROM dynamic_cluster_sfu_reservations
 WHERE tenant_id=$1 AND room_id=$2 AND session_id='' AND expires_at>clock_timestamp()`, target.TenantID, target.RoomID).Scan(&seats, &ready))
	if seats != size || ready != 2 || offers.Load() != 2 {
		t.Fatalf("seats=%d ready=%d offers=%d", seats, ready, offers.Load())
	}
	t.Log("2 live sessions and 2 original offers; audio, camera and screen RTP in both directions before, during and after coordinator replacement")
	stopStream()
	var revision int64
	checkInventory := func(status, nodeStatus string, matched, missing int) {
		t.Helper()
		view, err := next.InspectMedia(ctx, d.DB, target.TenantID, target.RoomID)
		must(err)
		if view.Status != status || view.Generation != route.Generation || len(view.Nodes) != 1 || (revision != 0 && view.Revision != revision) {
			t.Fatalf("inventory: %+v, want %s, prior revision %d", view, status, revision)
		}
		revision = view.Revision
		o := view.Nodes[0]
		if o.Status != nodeStatus || o.Expected != 2 || o.Matched != matched || o.Missing != missing {
			t.Fatalf("inventory: %+v, want %s matched=%d missing=%d", o, nodeStatus, matched, missing)
		}
		t.Logf("SFU inventory %s/%s expected=%d matched=%d missing=%d", status, nodeStatus, o.Expected, o.Matched, o.Missing)
	}
	checkInventory("ok", "ok", 2, 0)
	tx, err := d.DB.BeginTx(ctx, nil)
	must(err)
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `SELECT 1 FROM dynamic_cluster_meetings WHERE tenant_id=$1 AND room_id=$2 FOR UPDATE`, target.TenantID, target.RoomID)
	must(err)
	busy, err := next.InspectMedia(ctx, d.DB, target.TenantID, target.RoomID)
	must(err)
	if busy.Status != "changed_during_probe" || len(busy.Nodes) != 0 {
		t.Fatalf("concurrent update: %+v", busy)
	}
	must(tx.Rollback())
	sfu.Close()
	checkInventory("unconfirmed", "unavailable", 0, 0)
	fresh, err := Start(ctx, Options{Listen: "127.0.0.1:0", Token: token, Capacity: size})
	must(err)
	t.Cleanup(fresh.Close)
	active.Store(fresh)
	checkInventory("unconfirmed", "generation_unconfirmed", 0, 0)
	// Only the coordinator can explicitly reassert ownership. A read must
	// never create that state or infer peer loss from a failed request.
	current := meetingmedia.Client{Origin: api.URL, HTTP: api.Client(), Token: token, Generation: route.Generation, Incarnation: route.Incarnation}
	must(current.Advance(ctx, target.RoomID))
	checkInventory("diverged", "diverged", 0, 2)
	if offers.Load() != 2 {
		t.Fatal("inspection triggered an offer")
	}
}

type clusterRTPPeer struct {
	pc     *webrtc.PeerConnection
	tracks [mediaCount]*webrtc.TrackLocalStaticRTP
	seq    uint16
}

func newClusterRTPPeer(t *testing.T, ctx context.Context, join meetings.Join, out chan<- clusterArrival) *clusterRTPPeer {
	t.Helper()
	var settings webrtc.SettingEngine
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	api, err := mediaAPI(settings)
	if err != nil {
		t.Fatal(err)
	}
	pc, err := api.NewPeerConnection(webrtc.Configuration{BundlePolicy: webrtc.BundlePolicyMaxBundle})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	c := &clusterRTPPeer{pc: pc}
	// Webinar viewers negotiate receive-only bundles.
	for i := 0; join.Slot >= 0 && i < mediaCount; i++ {
		codec := vp8
		if i == audioMedia {
			codec = opus
		}
		c.tracks[i], err = webrtc.NewTrackLocalStaticRTP(codec, trackNames[i], "test")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pc.AddTransceiverFromTrack(c.tracks[i], webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly}); err != nil {
			t.Fatal(err)
		}
	}
	for range meetingmedia.ReceiveCount(join.Room.StageSize, join.Slot) {
		for _, kind := range mediaKinds {
			if _, err := pc.AddTransceiverFromKind(kind, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
				t.Fatal(err)
			}
		}
	}
	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		id := fmt.Sprintf("%d:%s", join.Slot, track.ID())
		for {
			packet, _, err := track.ReadRTP()
			if err != nil {
				return
			}
			if len(packet.Payload) == 2 {
				select {
				case out <- clusterArrival{id, packet.Payload[1], time.Now()}:
				case <-ctx.Done():
					return
				}
			}
		}
	})
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-gathered:
	}
	return c
}

type mediaProof func(context.Context, cluster.FenceRequest) (cluster.FenceProof, error)

func (fn mediaProof) Fence(ctx context.Context, r cluster.FenceRequest) (cluster.FenceProof, error) {
	return fn(ctx, r)
}

type clusterArrival struct {
	id     string
	marker byte
	at     time.Time
}

type clusterStream struct {
	phase   atomic.Uint32
	last    map[string]time.Time
	gap     time.Duration
	packets int
}

func (s *clusterStream) send(ctx context.Context, clients [2]*clusterRTPPeer) error {
	ticker := time.NewTicker(30 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			phase := byte(s.phase.Load())
			for slot, c := range clients {
				c.seq++
				for m, track := range c.tracks {
					marker := phase*10 + byte(slot*mediaCount+m)
					if err := track.WriteRTP(&rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: c.seq, Timestamp: uint32(c.seq) * 3000, Marker: true}, Payload: []byte{0x10, marker}}); err != nil {
						return err
					}
				}
			}
		}
	}
}

// Keep receiving timestamps from the WebRTC callbacks through each phase.
// Only a fresh marker from the expected sender counts toward the next phase.
func (s *clusterStream) check(t *testing.T, ctx context.Context, received <-chan clusterArrival, phase byte) {
	t.Helper()
	if s.last == nil {
		s.last = map[string]time.Time{}
	}
	pending := map[string]byte{}
	for slot := range 2 {
		for m, name := range trackNames {
			pending[fmt.Sprintf("%d:slot-%d-%s", 1-slot, slot, name)] = phase*10 + byte(slot*mediaCount+m)
		}
	}
	s.phase.Store(uint32(phase))
	for len(pending) > 0 {
		select {
		case <-ctx.Done():
			t.Fatalf("RTP missing in phase %d: %v", phase, pending)
		case p := <-received:
			if prev, ok := s.last[p.id]; ok {
				s.gap = max(s.gap, p.at.Sub(prev))
			}
			s.last[p.id] = p.at
			s.packets++
			if wanted, ok := pending[p.id]; ok && p.marker == wanted {
				delete(pending, p.id)
			}
		}
	}
}
