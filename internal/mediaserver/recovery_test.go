// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"context"
	"encoding/pem"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/meetingmedia"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

// The two media probes and both room owners use real loopback TLS and Pion.
// The room has 500 publisher places, but only two active clients in this test.
// See TestLargeMeetingSubscriptionsPilot for the independent scale check.
func TestClusterMeetingSFURecovery(t *testing.T) {
	if os.Getenv("TAYGA_TEST_MEETING_MEDIA") != "1" {
		t.Skip("set TAYGA_TEST_MEETING_MEDIA=1")
	}
	st, _ := postgresfixture.Open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 28*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	d := &cluster.Directory{DB: st.DB(), Timeout: time.Minute}
	must(d.Init(ctx))
	const token = "test-private-sfu-recovery-token-1234567"
	const size = meetingmedia.MaxStageSize
	cfg := config.MeetingsConfig{RoomCapacity: size, MediaTokenEnv: "TAYGA_MEETINGS_RECOVERY_TOKEN", MediaCAFile: filepath.Join(t.TempDir(), "ca.pem")}
	t.Setenv(cfg.MediaTokenEnv, token)
	nodes := map[string]*Node{}
	var trusted []byte
	for range 3 {
		node, err := Start(ctx, Options{Listen: "127.0.0.1:0", Token: token, Capacity: size})
		must(err)
		t.Cleanup(node.Close)
		api := httptest.NewTLSServer(node)
		t.Cleanup(api.Close)
		trusted = append(trusted, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw})...)
		cfg.Nodes = append(cfg.Nodes, config.MeetingNodeConfig{URL: api.URL, Capacity: size})
		nodes[api.URL] = node
	}
	must(os.WriteFile(cfg.MediaCAFile, trusted, 0600))
	svc, err := meetings.Start(ctx, cfg)
	must(err)
	t.Cleanup(svc.Close)
	coord := cluster.Node{ID: "recovery", Incarnation: uuid.NewString(), URL: "https://coord.invalid", Capacity: 1, State: "starting"}
	must(d.Register(ctx, coord))
	must(d.RegisterCoordinator(ctx, coord, "site-a", 1))
	must(d.Activate(ctx, coord.ID, coord.Incarnation))
	target := cluster.MeetingTarget{TenantID: "org", RoomID: uuid.NewString(), OwnerID: "host", Create: true}
	route, err := d.ResolveMeeting(ctx, target)
	must(err)
	room := target.RoomID
	claim := meetings.CommandRoute{Tenant: "org", Room: room, Node: route.NodeID, Incarnation: route.Incarnation, Generation: route.Generation}
	commands := svc.ClusterRooms(d.DB, d.Timeout, false, size, nil)
	run := func(fn func(*meetings.Service) error) {
		t.Helper()
		var opErr error
		must(commands.Run(ctx, claim, "", func(one *meetings.Service) { opErr = fn(one) }))
		must(opErr)
	}
	accounts := [2]meetings.Account{{TenantID: "org", UserID: "host"}, {TenantID: "org", UserID: "member"}}
	var joins [2]meetings.Join
	for i, a := range accounts {
		run(func(one *meetings.Service) error {
			if _, err := one.EnsureRoom(accounts[0], room, meetings.CreateOptions{Title: "Recovery"}); err != nil {
				return err
			}
			var e error
			joins[i], e = one.Join(a, room)
			return e
		})
		if joins[i].Slot != i || joins[i].Room.StageSize != size {
			t.Fatal("unexpected allocation")
		}
	}
	var clients [2]*clusterRTPPeer
	received := make(chan clusterArrival, 1024)
	negotiate := func(i int) {
		t.Helper()
		clients[i] = newClusterRTPPeer(t, ctx, joins[i], received)
		var answer string
		run(func(one *meetings.Service) error {
			var e error
			answer, e = one.Negotiate(ctx, accounts[i], room, joins[i].Session, clients[i].pc.LocalDescription().SDP)
			return e
		})
		must(clients[i].pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}))
	}
	poll := func(i int, restart bool) meetings.State {
		t.Helper()
		var state meetings.State
		// Position of the opposite source equals its sender slot for stream.check.
		slots := [][]int{{2, 1}, {0}}
		run(func(one *meetings.Service) error {
			var e error
			state, e = one.Sync(ctx, accounts[i], room, joins[i].Session, meetings.StateRequest{MediaState: meetings.MediaState{Mic: true, Camera: true, Screen: true}, Subscriptions: slots[i], Restart: restart})
			return e
		})
		return state
	}
	packets := func(phase byte) {
		t.Helper()
		for i := range clients {
			st := poll(i, false)
			if st.Reconnect || len(st.Participants) != 2 {
				t.Fatalf("expected 2 connected users, got %+v", st)
			}
			for j, person := range st.Participants {
				if person.ID != joins[j].Session || person.Slot != joins[j].Slot {
					t.Fatal("session or slot changed")
				}
			}
		}
		var stream clusterStream
		sub, stop := context.WithCancel(ctx)
		defer stop()
		sent := make(chan error, 1)
		go func() { sent <- stream.send(sub, clients) }()
		stream.check(t, ctx, received, phase)
		stop()
		must(<-sent)
	}
	inspect := func() string {
		t.Helper()
		v, e := svc.InspectMedia(ctx, d.DB, "org", room)
		must(e)
		if v.Status != "ok" || len(v.Nodes) != 1 || v.Nodes[0].Matched != 2 {
			t.Fatalf("inventory %+v", v)
		}
		return v.Nodes[0].Origin
	}
	for i := range clients {
		negotiate(i)
	}
	packets(1)
	first := inspect()
	started := time.Now()
	nodes[first].Close()
	for i := range clients {
		if !poll(i, false).Reconnect {
			t.Fatalf("missing reconnect for slot %d", i)
		}
		must(clients[i].pc.Close())
	}
	run(func(one *meetings.Service) error {
		_, e := one.State(ctx, accounts[1], room, joins[0].Session, meetings.MediaState{})
		if !errors.Is(e, meetings.ErrNotFound) {
			t.Fatal("another user could reuse the host session")
		}
		_, e = one.Negotiate(ctx, accounts[0], room, joins[0].Session, "invalid sdp")
		if !errors.Is(e, meetings.ErrInvalid) {
			t.Fatalf("invalid retry %v", e)
		}
		return nil
	})
	if !poll(0, false).Reconnect {
		t.Fatal("retry lost the reserved seat")
	}
	for i := range clients {
		negotiate(i)
	}
	packets(2)
	elapsed := time.Since(started)
	second := inspect()
	if second == first {
		t.Fatal("expected second SFU")
	}
	t.Logf("500-seat room, stopped SFU, 2 unchanged sessions, 6 synthetic RTP streams restored after %s including an invalid retry", elapsed.Round(time.Millisecond))
	if !poll(1, true).Reconnect {
		t.Fatal("explicit restart failed")
	}
	must(clients[1].pc.Close())
	negotiate(1)
	packets(3)
	if inspect() != second {
		t.Fatal("single client restart changed the SFU")
	}
	// Plan a coordinator handover and lose the currently assigned SFU
	// before the new coordinator can advance its generation on that node.
	next, err := meetings.Start(ctx, cfg)
	must(err)
	t.Cleanup(next.Close)
	replacement := cluster.Node{ID: "next", Incarnation: uuid.NewString(), URL: "https://next.invalid", Capacity: 1, State: "starting"}
	must(d.Register(ctx, replacement))
	must(d.RegisterCoordinator(ctx, replacement, "site-b", 1))
	must(d.Activate(ctx, replacement.ID, replacement.Incarnation))
	must(d.Drain(ctx, coord.ID, coord.Incarnation))
	report, err := d.ReassignMeetings(ctx, 1)
	must(err)
	if report.Transferred != 1 {
		t.Fatal("no coordinator handover")
	}
	nodes[second].Close()
	commands = next.ClusterRooms(d.DB, d.Timeout, false, size, nil)
	must(commands.Sweep(ctx, replacement.ID, replacement.Incarnation))
	route, err = d.ResolveMeeting(ctx, target)
	must(err)
	if route.NodeID != replacement.ID || route.Generation != claim.Generation+1 {
		t.Fatal("missing generation change")
	}
	claim.Node, claim.Incarnation, claim.Generation = route.NodeID, route.Incarnation, route.Generation
	for i := range clients {
		if !poll(i, false).Reconnect {
			t.Fatal("missing recovery on new coordinator")
		}
		must(clients[i].pc.Close())
		negotiate(i)
	}
	packets(4)
	if third := inspect(); third == second || third == first {
		t.Fatal("did not move to third SFU")
	}
	t.Log("planned coordinator change with simultaneous SFU outage restored both clients and all six RTP streams on a third SFU")
}
