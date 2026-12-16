package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/httpapi"
	"github.com/tayga/tms/internal/mediaserver"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
	"github.com/tayga/tms/internal/vks"
)

type pilotRoom struct {
	room, ownerID, ownerToken, peerID, peerToken string
	joined                                       [2]meetings.Join
	route                                        string
}

type pilotBackend struct {
	node cluster.Node
	stop func()
}

// The only proof source in this test is the fixture. The original process
// has already been stopped. Never invoke an external fencing program here.
type pilotFencer struct{ stopped cluster.Node }

func (p pilotFencer) Fence(_ context.Context, req cluster.FenceRequest) (cluster.FenceProof, error) {
	if req.Node.ID != p.stopped.ID || req.Node.Incarnation != p.stopped.Incarnation {
		return cluster.FenceProof{}, fmt.Errorf("live backend selected for fencing")
	}
	return cluster.FenceProof{Attempt: req.Attempt, NodeID: req.Node.ID, Incarnation: req.Node.Incarnation, PoweredOff: true,
		Evidence: "fixture: local coordinator and service stopped"}, nil
}

// Each pair of authenticated joins races through different frontends.
// The SFUs acknowledge ownership changes over HTTPS. This exercises the
// control plane, without any SDP exchange or media throughput measurement.
func TestMeetingPilot500Rooms(t *testing.T) {
	const total = 500
	ctx := t.Context()
	st, dsn := postgresfixture.Open(t)
	d := &cluster.Directory{DB: st.DB(), Timeout: 5 * time.Minute}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(d.Init(ctx))
	tenant, err := st.CreateTenant(ctx, "meeting-pilot")
	must(err)
	domain, err := st.CreateDomain(ctx, tenant.ID, "meeting-pilot.test")
	must(err)
	cfg := config.Default()
	cfg.Storage = config.StorageConfig{Driver: "postgres", Postgres: config.PostgresConfig{DSN: dsn}}
	cfg.VKS = config.VKSConfig{Enabled: true, Provider: string(vks.ProviderSFU)}
	cfg.Cluster.MeetingRouting = true
	layer := auth.NewLayer(st, cfg.LDAP, cfg.MFA, cfg.OIDC)
	newUser := func(name string) (*storage.User, string) {
		t.Helper()
		u, err := st.CreateUser(ctx, &storage.User{
			TenantID: tenant.ID, DomainID: domain.ID, LocalPart: name, Email: name + "@" + domain.Name,
			Enabled: true, AuthSource: "local", Roles: storage.RoleUser,
		})
		must(err)
		pair, err := layer.Tokens.IssueTokens(ctx, u.ID)
		must(err)
		return u, pair.AccessToken
	}
	rooms := vks.Meetings{Store: st, Policy: vks.Effective{Provider: vks.ProviderSFU, Enabled: true}}
	var invitations []*pilotRoom
	byID := make(map[string]*pilotRoom)
	for i := range total / 4 {
		owner, token := newUser(fmt.Sprintf("host%d", i))
		for j := range 4 {
			peer, peerToken := newUser(fmt.Sprintf("peer%d", len(invitations)))
			m, err := rooms.Create(ctx, owner, fmt.Sprintf("Meeting %d/%d", i, j), []string{peer.ID})
			must(err)
			inv := &pilotRoom{room: m.Room, ownerID: owner.ID, ownerToken: token, peerID: peer.ID, peerToken: peerToken}
			id, err := uuid.Parse(strings.TrimPrefix(m.Room, "tms-"))
			must(err)
			byID[id.String()] = inv
			invitations = append(invitations, inv)
		}
	}

	fronts, startBackend := startMeetingPilot(t, cfg, d, st)
	first, second := startBackend("dc-1"), startBackend("dc-2")
	// A valid token from an uninvited organizer must not acquire a room.
	front := fronts[0]
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, front.URL+"/api/v1/vks/sfu/"+invitations[0].room+"/join", nil)
	must(err)
	req.Header.Set("Authorization", "Bearer "+invitations[len(invitations)-1].ownerToken)
	resp, err := front.Client().Do(req)
	must(err)
	resp.Body.Close()
	if resp.StatusCode < 400 || resp.StatusCode >= 500 {
		t.Fatalf("uninvited participant got HTTP %d", resp.StatusCode)
	}
	before, err := d.Coordinators(ctx)
	must(err)
	for _, c := range before {
		if c.Rooms != 0 {
			t.Fatalf("uninvited participant acquired a route on %s", c.NodeID)
		}
	}

	// The first pair of requests competes through two frontends. Replays
	// use the opposite frontend to rule out affinity and process caches.
	start := time.Now()
	concurrency := 8
	if os.Getenv("TAYGA_TEST_MEETING_BURST") == "1" {
		concurrency = total
	}
	t.Logf("%d simultaneous room-opening workers", concurrency)
	joinAll := func(n int, replay bool) {
		t.Helper()
		var workers, ready sync.WaitGroup
		gate := make(chan struct{})
		ready.Add(n)
		for worker := range n {
			workers.Go(func() {
				ready.Done()
				<-gate
				for i := worker; i < len(invitations) && !t.Failed(); i += n {
					testConcurrentMeetingJoin(t, fronts, invitations[i], replay)
				}
			})
		}
		ready.Wait()
		close(gate)
		workers.Wait()
		if t.Failed() {
			t.FailNow()
		}
	}
	joinAll(concurrency, false)
	elapsed := time.Since(start)
	initial := checkPilotRooms(t, d, tenant.ID, byID, nil, first.node, second.node)
	t.Logf("one tenant, %d hosts, %d concurrent rooms, %d authenticated joins in %s, no SDP or media", total/4, total, 2*total, elapsed.Round(time.Millisecond))

	// A third backend has never seen these rooms. Stop the first server and
	// its service, then expire the heartbeat instead of sleeping past the lease.
	spare := startBackend("spare")
	var sample *pilotRoom
	for id, state := range initial {
		if state.node == first.node.ID {
			sample = byID[id]
			break
		}
	}
	getRoom := func(want int) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, front.URL+"/api/v1/vks/sfu/"+sample.room, nil)
		must(err)
		req.Header.Set("Authorization", "Bearer "+sample.ownerToken)
		resp, err := front.Client().Do(req)
		must(err)
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("GET during coordinator replacement: status %d, want %d", resp.StatusCode, want)
		}
		if want == http.StatusOK {
			var room meetings.Room
			must(json.NewDecoder(resp.Body).Decode(&room))
			if room.ID != sample.room {
				t.Fatal("different room after takeover")
			}
		}
	}
	restart := time.Now()
	mode := "fenced"
	worker := cluster.RecoveryWorker{Directory: d, Self: spare.node.ID, Meetings: true, Interval: time.Second,
		OnError: func(id string, err error) { t.Errorf("recovery %s: %v", id, err) }}
	if os.Getenv("TAYGA_TEST_MEETING_DRAIN") == "1" {
		mode = "drain"
		must(d.Drain(ctx, first.node.ID, first.node.Incarnation))
		getRoom(http.StatusOK)
	} else {
		first.stop()
		_, err = d.DB.ExecContext(ctx, `UPDATE dynamic_cluster_nodes SET heartbeat=clock_timestamp()-interval '10 minutes' WHERE node_id=$1 AND incarnation=$2`, first.node.ID, first.node.Incarnation)
		must(err)
		getRoom(http.StatusServiceUnavailable)
		worker.Fencer = pilotFencer{first.node}
	}
	// No request from a browser should be needed to reassign and adopt
	// all 250 snapshots, including the media generation acknowledgement.
	live, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = worker.Run(live) }()
	defer func() { cancel(); <-done }()
	for {
		var count int
		must(d.DB.QueryRowContext(ctx, `SELECT count(*) FROM dynamic_cluster_meetings m
 JOIN dynamic_cluster_meeting_state s USING (tenant_id,room_id,generation)
 WHERE m.node_id=$1 AND m.incarnation=$2 AND m.generation=2 AND NOT released`, spare.node.ID, spare.node.Incarnation).Scan(&count))
		if count == total/2 {
			break
		}
		if time.Since(restart) > 25*time.Second || t.Failed() {
			t.Fatalf("only %d rooms adopted without client requests", count)
		}
		time.Sleep(25 * time.Millisecond)
	}
	cancel()
	<-done
	var proofs int
	must(d.DB.QueryRowContext(ctx, `SELECT count(*) FROM dynamic_cluster_fences WHERE node_id=$1 AND incarnation=$2`, first.node.ID, first.node.Incarnation).Scan(&proofs))
	if mode == "fenced" && proofs != 1 || mode == "drain" && proofs != 0 {
		t.Fatalf("invalid proof count %d for %s", proofs, mode)
	}
	t.Logf("%s: 250 room snapshots and SFU generations adopted without client requests in %s, %d fence proofs", mode, time.Since(restart).Round(time.Millisecond), proofs)
	getRoom(http.StatusOK)
	joinAll(32, true)
	checkPilotRooms(t, d, tenant.ID, byID, initial, spare.node, second.node)
	t.Logf("%s: %d rooms moved, %d unchanged; %d identical sessions and slots via opposite frontends in %s including verification, %s from initial launch", mode, total/2, total/2, 2*total, time.Since(restart).Round(time.Millisecond), time.Since(start).Round(time.Millisecond))
}

type pilotState struct {
	node, origin  string
	snapshot      [32]byte
	reservedUntil time.Time
}

// Inspect the committed state, not just HTTP success codes. Identical replay
// must preserve every lease, session, user and slot, including on the spare.
// One stage reservation is shared by the two participants in each room.
func checkPilotRooms(t *testing.T, d *cluster.Directory, tenant string, byID map[string]*pilotRoom, initial map[string]pilotState, active, stable cluster.Node) map[string]pilotState {
	t.Helper()
	rows, err := d.DB.QueryContext(t.Context(), `
SELECT m.room_id,m.node_id,m.incarnation,m.generation,s.revision,s.snapshot,r.origin,r.expires_at,r.slots
FROM dynamic_cluster_meetings m
JOIN dynamic_cluster_meeting_state s USING (tenant_id,room_id,generation)
JOIN dynamic_cluster_sfu_reservations r USING (tenant_id,room_id)
WHERE m.tenant_id=$1 AND NOT m.released`, tenant)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]pilotState{}
	counts, load := map[string]int{}, map[string]int{}
	oldest := time.Time{}
	for rows.Next() {
		var id, origin string
		var route cluster.Route
		var revision, slots int
		var wire []byte
		var expiry time.Time
		if err := rows.Scan(&id, &route.NodeID, &route.Incarnation, &route.Generation, &revision, &wire, &origin, &expiry, &slots); err != nil {
			t.Fatal(err)
		}
		inv := byID[id]
		route.Account = (cluster.MeetingTarget{TenantID: tenant, RoomID: id}).Key()
		if inv == nil || seen[id].node != "" || inv.route != route.String() || slots != meetings.Capacity {
			t.Fatalf("unexpected or duplicate reservation for %s on %s", id, route)
		}
		state := pilotState{route.NodeID, origin, sha256.Sum256(wire), expiry}
		expected, generation := active, int64(1)
		if initial == nil {
			if route.NodeID == stable.ID {
				expected = stable
			}
		} else {
			before := initial[id]
			if before.node == stable.ID {
				expected = stable
			} else {
				generation = 2
			}
			if state.origin != before.origin || state.snapshot != before.snapshot || !state.reservedUntil.Equal(before.reservedUntil) {
				t.Fatalf("changed reservation or snapshot for room %s", id)
			}
		}
		if route.NodeID != expected.ID || route.Incarnation != expected.Incarnation || route.Generation != generation || revision != int(generation)+1 {
			t.Fatalf("unexpected owner or revision for %s: %s revision %d", id, route, revision)
		}
		var snapshot struct {
			Stage   string
			Members []struct {
				ID, User, Origin string
				Slot             int
				Expires          time.Time
			}
		}
		if err := json.Unmarshal(wire, &snapshot); err != nil {
			t.Fatal(err)
		}
		if len(snapshot.Members) != 2 || origin != snapshot.Stage {
			t.Fatalf("unexpected session count or stage for %s", id)
		}
		var matched [2]bool
		for _, p := range snapshot.Members {
			index := 0
			if p.User == inv.peerID {
				index = 1
			} else if p.User != inv.ownerID {
				t.Fatal("unexpected participant")
			}
			if matched[index] || p.ID != inv.joined[index].Session || p.Slot != inv.joined[index].Slot || p.Origin != origin {
				t.Fatalf("participant or slot changed for room %s", id)
			}
			matched[index] = true
			if oldest.IsZero() || p.Expires.Before(oldest) {
				oldest = p.Expires
			}
		}
		if expiry.Before(oldest) {
			oldest = expiry
		}
		seen[id] = state
		counts[route.NodeID]++
		load[origin] += slots
		if load[origin] > 1000 {
			t.Fatalf("SFU %s over capacity", origin)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(byID) != 500 || len(seen) != len(byID) || counts[active.ID] != 250 || counts[stable.ID] != 250 || len(load) != 12 {
		t.Fatalf("assignment mismatch: %d rooms, %v, %d SFUs", len(seen), counts, len(load))
	}
	if !time.Now().Before(oldest) {
		t.Fatal("at least one of the 1000 simultaneous session leases expired before verification")
	}
	t.Logf("%s and %s: 250 active rooms each, %d shared SFUs, %d slots reserved, %d sessions valid before lease expiry", active.ID, stable.ID, len(load), len(seen)*meetings.Capacity, len(seen)*2)
	return seen
}

func startMeetingPilot(t *testing.T, cfg *config.Config, d *cluster.Directory, st storage.Driver) (fronts [2]*httptest.Server, startBackend func(string) pilotBackend) {
	t.Helper()
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	issue := testClusterCertificates(t)
	token := strings.Repeat("x", 40)
	t.Setenv("TAYGA_MEETING_PILOT_TOKEN", token)
	media := config.MeetingsConfig{MediaTokenEnv: "TAYGA_MEETING_PILOT_TOKEN", MediaCAFile: filepath.Join(t.TempDir(), "sfu-ca.pem")}
	var roots []byte
	for range 12 {
		n, err := mediaserver.Start(ctx, mediaserver.Options{Listen: "127.0.0.1:0", Token: token, Capacity: 1000})
		must(err)
		t.Cleanup(n.Close)
		sfu := httptest.NewTLSServer(n)
		t.Cleanup(sfu.Close)
		roots = append(roots, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: sfu.Certificate().Raw})...)
		media.Nodes = append(media.Nodes, config.MeetingNodeConfig{URL: sfu.URL, Capacity: 1000})
	}
	must(os.WriteFile(media.MediaCAFile, roots, 0600))
	startBackend = func(site string) pilotBackend {
		backendAuth := auth.NewLayer(st, cfg.LDAP, cfg.MFA, cfg.OIDC)
		backend := httptest.NewUnstartedServer(nil)
		node := cluster.Node{ID: "coordinator-" + site, Incarnation: uuid.NewString(),
			URL: "https://" + backend.Listener.Addr().String(), Capacity: 1, State: "starting"}
		serverTLS, _, err := cluster.LoadTLS(issue(node.ID))
		must(err)
		backend.TLS = serverTLS
		must(d.Register(ctx, node))
		bc := *cfg
		bc.Cluster.NodeID, bc.Cluster.Endpoint = node.ID, node.URL
		bc.Cluster.Role, bc.Cluster.MeetingSite, bc.Cluster.MeetingRooms = "backend", site, 256
		// Each service reserves up to twenty slots per room when the first user joins.
		bc.Meetings = media
		service, err := meetings.Start(ctx, bc.Meetings)
		must(err)
		live, cancel := context.WithCancel(ctx)
		var pulses sync.WaitGroup
		stop := sync.OnceFunc(func() { cancel(); pulses.Wait(); backend.Close(); service.Close() })
		t.Cleanup(stop)
		api := httpapi.New(&bc, nil, st, backendAuth, nil, nil, nil)
		api.SetMeetings(service)
		handler := api.DurableMeetingHandler(d.DB)
		guard := cluster.HTTPBackend{
			Directory: d, Node: node, Frontends: map[string]bool{"front-dc-1": true, "front-dc-2": true},
			Account: func(r *http.Request) (string, error) { return dynamicAccount(&bc, backendAuth, r) },
			Meeting: clusterMeetingResolver(&bc, backendAuth),
		}
		backend.Config.Handler, err = guard.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			route, ok := cluster.RequestRoute(r.Context())
			if !ok || route.NodeID != node.ID || route.Incarnation != node.Incarnation || route.Generation < 1 {
				http.Error(w, "unverified owner", http.StatusConflict)
				return
			}
			w.Header().Set("X-Test-Meeting-Route", route.String())
			handler.ServeHTTP(w, r)
		}))
		must(err)
		must(d.RegisterCoordinator(ctx, node, site, bc.Cluster.MeetingRooms))
		backend.StartTLS()
		must(d.Activate(ctx, node.ID, node.Incarnation))
		pulses.Go(func() { api.MaintainMeetingRooms(live, d.DB, node) })
		// The production backend renews its heartbeat. Keep the same freshness
		// checks in the fixture, including during slower race-detector runs.
		pulses.Go(func() {
			tick := time.NewTicker(5 * time.Second)
			defer tick.Stop()
			for {
				select {
				case <-live.Done():
					return
				case <-tick.C:
					if err := d.Heartbeat(live, node.ID, node.Incarnation); err != nil && live.Err() == nil {
						t.Errorf("coordinator heartbeat: %v", err)
						return
					}
				}
			}
		})
		return pilotBackend{node, stop}
	}
	for i := range fronts {
		frontAuth := auth.NewLayer(st, cfg.LDAP, cfg.MFA, cfg.OIDC)
		site := fmt.Sprintf("dc-%d", i+1)
		fc := *cfg
		fc.Cluster.NodeID = "front-" + site
		fc.Cluster.Role, fc.Cluster.MeetingSite = "frontend", site
		_, clientTLS, err := cluster.LoadTLS(issue(fc.Cluster.NodeID))
		must(err)
		front := cluster.HTTPFrontend{
			Directory: &cluster.Directory{DB: st.DB(), Timeout: d.Timeout}, TLS: clientTLS,
			Account: func(r *http.Request) (string, error) { return dynamicAccount(&fc, frontAuth, r) },
			Meeting: clusterMeetingResolver(&fc, frontAuth),
		}
		fh, err := front.Handler()
		must(err)
		// Separate the simultaneous room commands from the operating system's
		// TCP accept queue. Keep the cold HTTP/1.1 case available explicitly.
		cold := os.Getenv("TAYGA_TEST_MEETING_COLD_TCP") == "1"
		fronts[i] = httptest.NewUnstartedServer(fh)
		if cold {
			fronts[i].Start()
		} else {
			fronts[i].EnableHTTP2 = true
			fronts[i].Config.HTTP2 = &http.HTTP2Config{MaxConcurrentStreams: 1024}
			fronts[i].StartTLS()
		}
		fronts[i].Client().Timeout = 30 * time.Second
		t.Cleanup(fronts[i].Close)
		if !cold {
			resp, err := fronts[i].Client().Get(fronts[i].URL + "/api/v1/vks/sfu/tms-00000000000000000000000000000000")
			must(err)
			resp.Body.Close()
			if resp.ProtoMajor != 2 || resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("unexpected warmup response: %s %d", resp.Proto, resp.StatusCode)
			}
		}
	}

	return fronts, startBackend
}

func testConcurrentMeetingJoin(t *testing.T, fronts [2]*httptest.Server, inv *pilotRoom, replay bool) {
	room, ownerToken, peerToken := inv.room, inv.ownerToken, inv.peerToken
	if replay {
		fronts[0], fronts[1] = fronts[1], fronts[0]
	}
	t.Helper()
	ctx := t.Context()
	var pair, ready sync.WaitGroup
	ready.Add(len(fronts))
	var joined [2]meetings.Join
	var routes [2]string
	gate := make(chan struct{})
	for j, token := range [2]string{ownerToken, peerToken} {
		pair.Go(func() {
			front := fronts[j]
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, front.URL+"/api/v1/vks/sfu/"+room+"/join", nil)
			ready.Done()
			if err != nil {
				t.Error(err)
				return
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Idempotency-Key", fmt.Sprintf("%s-%d", room, j))
			<-gate
			resp, err := front.Client().Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusCreated {
				t.Errorf("room %s frontend %d: join status %d", room, j, resp.StatusCode)
				return
			}
			routes[j] = resp.Header.Get("X-Test-Meeting-Route")
			if err := json.NewDecoder(resp.Body).Decode(&joined[j]); err != nil {
				t.Error(err)
			}
		})
	}
	ready.Wait()
	close(gate)
	pair.Wait()
	if t.Failed() {
		return
	}
	a, b := joined[0], joined[1]
	if routes[0] == "" || routes[0] != routes[1] || a.Room.ID != room || b.Room.ID != room ||
		a.Session == "" || b.Session == "" || a.Session == b.Session || min(a.Slot, b.Slot) != 0 || max(a.Slot, b.Slot) != 1 {
		t.Errorf("room %s: expected one assignment and two distinct sessions, got routes %v slots %d/%d", room, routes, a.Slot, b.Slot)
	}

	if replay {
		for i := range joined {
			if joined[i].Session != inv.joined[i].Session || joined[i].Slot != inv.joined[i].Slot {
				t.Errorf("session changed for room %s", room)
			}
		}
	} else {
		inv.joined = joined
	}
	inv.route = routes[0]
}
