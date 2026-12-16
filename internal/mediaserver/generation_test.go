// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pion/webrtc/v4"
	"github.com/tayga/tms/internal/meetingmedia"
)

func generationNode(t *testing.T) *Node {
	t.Helper()
	n := &Node{ctx: t.Context(), token: "test", capacity: 20, rooms: make(map[string]*conference), generations: make(map[string]generationMark)}
	t.Cleanup(func() { n.reap(time.Now(), true) })
	return n
}

func establishedPeer(t *testing.T, id string) *peer {
	t.Helper()
	api, err := mediaAPI(webrtc.SettingEngine{})
	if err != nil {
		t.Fatal(err)
	}
	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	return &peer{id: id, pc: pc, expires: time.Now().Add(time.Second)}
}

func (n *Node) testCommand(method, path string, g commandGeneration, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, meetingmedia.Path+path, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+n.token)
	g.acknowledge(req.Header)
	res := httptest.NewRecorder()
	n.ServeHTTP(res, req)
	return res
}

func expectCommand(t *testing.T, n *Node, method, path string, g commandGeneration, want int) {
	t.Helper()
	res := n.testCommand(method, path, g, nil)
	if res.Code != want {
		t.Fatalf("%s %s: got %d want %d", method, path, res.Code, want)
	}
	got, valid := readGeneration(res.Header())
	if !valid || (want == 204 || want == 404 && g.number != 0) && got != g || want == 412 && got.number != 0 {
		t.Fatalf("unexpected generation acknowledgement %+v for %d", got, res.Code)
	}
}

func TestGenerationFloor(t *testing.T) {
	n := generationNode(t)
	id, session := uuid.NewString(), uuid.NewString()
	barrier, peerPath := id+"/generation", id+"/peers/"+session
	legacy := commandGeneration{}
	first := commandGeneration{1, uuid.New()}
	second := commandGeneration{2, uuid.New()}
	expectCommand(t, n, "PUT", peerPath, legacy, 404)
	expectCommand(t, n, "PUT", barrier, legacy, 400)
	expectCommand(t, n, "PUT", barrier, first, 204)
	expectCommand(t, n, "PUT", barrier, first, 204)
	expectCommand(t, n, "PUT", peerPath, first, 404)
	expectCommand(t, n, "PUT", barrier, commandGeneration{1, uuid.New()}, 412)
	expectCommand(t, n, "PUT", barrier, legacy, 412)
	if len(n.rooms) != 0 || n.peers != 0 {
		t.Fatal("barrier or lease probe created a room")
	}

	room, err := n.getRoom(id, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	p := establishedPeer(t, session)
	expires := p.expires
	room.peers[session] = p
	n.peers++
	expectCommand(t, n, "PUT", barrier, second, 204)
	for _, bad := range []commandGeneration{legacy, first, {2, first.boot}} {
		for _, method := range []string{"POST", "PUT", "DELETE"} {
			expectCommand(t, n, method, peerPath, bad, 412)
		}
	}
	if room.peers[session] != p || !p.expires.Equal(expires) || n.peers != 1 {
		t.Fatal("barrier or stale request touched existing peer")
	}
	expectCommand(t, n, "PUT", peerPath, second, 204)
	if !p.expires.After(expires) {
		t.Fatal("current owner failed to refresh peer")
	}
	third := commandGeneration{3, uuid.New()}
	expectCommand(t, n, "DELETE", peerPath, third, 204)
	expectCommand(t, n, "DELETE", peerPath, third, 204)
	if room.peers[session] != nil || n.peers != 0 {
		t.Fatal("peer not detached")
	}
	expectCommand(t, n, "PUT", barrier, second, 412)
	expectCommand(t, n, "PUT", peerPath, third, 404)
	expectCommand(t, n, "PUT", uuid.NewString()+"/peers/"+session, legacy, 404)
}

func TestGenerationRejectsMalformedCommands(t *testing.T) {
	n := generationNode(t)
	id := uuid.NewString()
	boot := "aabbccdd-ffff-4111-8555-123456789abc"
	for _, tc := range []struct {
		number, incarnation string
		duplicate           string
	}{
		{"1", "", ""}, {"", boot, ""}, {"0", boot, ""}, {"-1", boot, ""}, {"+1", boot, ""}, {"01", boot, ""},
		{"9223372036854775808", boot, ""}, {"1", "invalid", ""}, {"1", uuid.Nil.String(), ""},
		{"1", strings.ToUpper(boot), ""}, {"1", boot, meetingmedia.IncarnationHeader}, {"1", boot, meetingmedia.GenerationHeader},
	} {
		req := httptest.NewRequest("PUT", meetingmedia.Path+id+"/generation", nil)
		req.Header.Set("Authorization", "Bearer "+n.token)
		if tc.number != "" {
			req.Header.Set(meetingmedia.GenerationHeader, tc.number)
		}
		if tc.incarnation != "" {
			req.Header.Set(meetingmedia.IncarnationHeader, tc.incarnation)
		}
		if tc.duplicate != "" {
			req.Header.Add(tc.duplicate, req.Header.Get(tc.duplicate))
		}
		res := httptest.NewRecorder()
		n.ServeHTTP(res, req)
		if res.Code != 400 {
			t.Fatalf("invalid headers %+v accepted with %d", tc, res.Code)
		}
	}
	for _, path := range []string{strings.ToUpper(boot) + "/generation", "%61" + boot[1:] + "/generation", boot + "/peers/" + strings.ToUpper(boot), uuid.Nil.String() + "/generation"} {
		if res := n.testCommand("PUT", path, commandGeneration{1, uuid.New()}, nil); res.Code != 404 || res.Header().Get(meetingmedia.GenerationHeader) != "" {
			t.Fatal("accepted noncanonical route", path)
		}
	}
	if len(n.generations) != 0 {
		t.Fatal("malformed request moved a floor")
	}
}

func TestGenerationRetentionAndBound(t *testing.T) {
	n := generationNode(t)
	id := uuid.NewString()
	current := commandGeneration{2, uuid.New()}
	old := commandGeneration{1, uuid.New()}
	expectCommand(t, n, "PUT", id+"/generation", current, 204)
	room, err := n.getRoom(id, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(generationRetention + time.Minute)
	room.keepUntil = now.Add(time.Hour)
	n.reap(now, false)
	expectCommand(t, n, "PUT", id+"/generation", old, 412)
	room.keepUntil = now
	n.reap(now, false)
	n.reap(now.Add(generationRetention-time.Second), false)
	expectCommand(t, n, "PUT", id+"/generation", old, 412)
	n.reap(now.Add(generationRetention), false)
	if len(n.generations) != 0 {
		t.Fatal("deleted room floor survived its retention interval")
	}
	expectCommand(t, n, "PUT", id+"/generation", current, 204)
	for i := 1; i < maxGenerationMarks; i++ {
		n.generations[strconv.Itoa(i)] = generationMark{current, time.Now().Add(generationRetention)}
	}
	expectCommand(t, n, "PUT", uuid.NewString()+"/generation", current, 503)
	expectCommand(t, n, "PUT", id+"/generation", old, 412)
	expectCommand(t, n, "PUT", id+"/generation", commandGeneration{3, uuid.New()}, 204)
	n.reap(time.Now().Add(generationRetention+time.Minute), false)
	if len(n.generations) != 0 {
		t.Fatal("barrier-only rooms leaked generation marks")
	}
}

func TestGenerationConcurrentDelete(t *testing.T) {
	n := generationNode(t)
	id := uuid.NewString()
	room, err := n.getRoom(id, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	first := commandGeneration{1, uuid.New()}
	expectCommand(t, n, "PUT", id+"/generation", first, 204)
	for range 64 {
		p := establishedPeer(t, uuid.NewString())
		room.peers[p.id] = p
		n.peers++
		next := commandGeneration{first.number + 1, uuid.New()}
		deleted := make(chan int, 1)
		go func() { deleted <- n.testCommand("DELETE", id+"/peers/"+p.id, first, nil).Code }()
		expectCommand(t, n, "PUT", id+"/generation", next, 204)
		n.mu.Lock()
		kept := room.peers[p.id] == p
		n.mu.Unlock()
		status := <-deleted
		if kept && (status != 412 || room.peers[p.id] != p) || !kept && status != 204 {
			t.Fatalf("non-atomic deletion, kept=%t status=%d", kept, status)
		}
		if kept {
			expectCommand(t, n, "DELETE", id+"/peers/"+p.id, next, 204)
		}
		first = next
	}
}

func TestGenerationRejectsInflightNegotiation(t *testing.T) {
	n := generationNode(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	// Hold ICE gathering between reservation and publication. A barrier
	// must be able to advance without waiting for this network operation.
	blocked, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	var settings webrtc.SettingEngine
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	settings.SetIncludeLoopbackCandidate(true)
	var held atomic.Bool
	settings.SetIPFilter(func(ip net.IP) bool {
		if held.CompareAndSwap(false, true) {
			close(blocked)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return ip.IsLoopback()
	})
	api, err := mediaAPI(settings)
	if err != nil {
		t.Fatal(err)
	}
	n.api = api
	client, err := mediaAPI(webrtc.SettingEngine{})
	if err != nil {
		t.Fatal(err)
	}
	pc, err := client.NewPeerConnection(webrtc.Configuration{BundlePolicy: webrtc.BundlePolicyMaxBundle})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	for m := range mediaCount {
		codec := vp8
		if m == audioMedia {
			codec = opus
		}
		track, err := webrtc.NewTrackLocalStaticRTP(codec, trackNames[m], "meeting")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pc.AddTransceiverFromTrack(track, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly}); err != nil {
			t.Fatal(err)
		}
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(meetingmedia.Offer{StageSize: 1, Slot: 0, SDP: offer.SDP})
	if err != nil {
		t.Fatal(err)
	}
	id, session := uuid.NewString(), uuid.NewString()
	path := id + "/peers/" + session
	first, second := commandGeneration{1, uuid.New()}, commandGeneration{2, uuid.New()}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- n.testCommand("POST", path, first, body) }()
	select {
	case <-blocked:
	case res := <-done:
		t.Fatalf("offer finished before ICE barrier: %d", res.Code)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	expectCommand(t, n, "PUT", id+"/generation", second, 204)
	expectCommand(t, n, "PUT", path, second, 404)
	// Reuse the same session and seat while the previous offer is still
	// pending. Its eventual cleanup cannot delete the replacement.
	res := n.testCommand("POST", path, second, body)
	if g, ok := readGeneration(res.Header()); res.Code != 200 || !ok || g != second {
		t.Fatalf("fresh offer failed: %d", res.Code)
	}
	unblock()
	select {
	case res := <-done:
		if res.Code != 412 {
			t.Fatalf("stale offer returned %d", res.Code)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	expectCommand(t, n, "DELETE", path, first, 412)
	expectCommand(t, n, "PUT", path, second, 204)
}
