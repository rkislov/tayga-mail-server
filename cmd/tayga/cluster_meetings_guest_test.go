// SPDX-License-Identifier: Apache-2.0
package main

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/httpapi"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/meetingmedia"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
	"github.com/tayga/tms/internal/vks"
)

const coordinatorMediaToken = "cluster-test-sfu-token-with-thirty-two-characters"

// Each fixture owns one active room. Only a generation acknowledgement
// authorizes subsequent peer operations, including deletion after a commit.
type coordinatorMediaFixture struct {
	server            *httptest.Server
	config            config.MeetingsConfig
	removed           chan string
	mu                sync.Mutex
	room, incarnation string
	generation        int64
}

func newCoordinatorMediaFixture(t *testing.T, dir string) *coordinatorMediaFixture {
	t.Helper()
	t.Setenv("TAYGA_TEST_COORDINATOR_MEDIA", coordinatorMediaToken)
	sfu := &coordinatorMediaFixture{removed: make(chan string, 4)}
	peers := make(map[string]bool)
	sfu.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.Header.Get("Authorization") != "Bearer "+coordinatorMediaToken {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		sfu.mu.Lock()
		defer sfu.mu.Unlock()
		if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
			_ = json.NewEncoder(w).Encode(meetingmedia.Health{Ready: true, Capacity: 20, Peers: len(peers)})
			return
		}
		path, ok := strings.CutPrefix(r.URL.Path, meetingmedia.Path)
		room, action, split := strings.Cut(path, "/")
		generation, err := strconv.ParseInt(r.Header.Get(meetingmedia.GenerationHeader), 10, 64)
		boot := r.Header.Get(meetingmedia.IncarnationHeader)
		if !ok || !split || uuid.Validate(room) != nil || len(r.Header.Values(meetingmedia.GenerationHeader)) != 1 ||
			len(r.Header.Values(meetingmedia.IncarnationHeader)) != 1 || err != nil || generation < 1 || uuid.Validate(boot) != nil {
			t.Errorf("missing or invalid media route on %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if (sfu.room != "" && sfu.room != room) || generation < sfu.generation ||
			(generation == sfu.generation && sfu.incarnation != boot) {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		w.Header().Set(meetingmedia.GenerationHeader, r.Header.Get(meetingmedia.GenerationHeader))
		w.Header().Set(meetingmedia.IncarnationHeader, boot)
		if r.Method == http.MethodPut && action == "generation" && r.ContentLength == 0 {
			sfu.room, sfu.generation, sfu.incarnation = room, generation, boot
			w.WriteHeader(http.StatusNoContent)
			return
		}
		id, ok := strings.CutPrefix(action, "peers/")
		if !ok || uuid.Validate(id) != nil || sfu.generation != generation {
			t.Errorf("unexpected media operation before claim: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		if r.Method != http.MethodPost && !peers[id] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Method {
		case http.MethodPost:
			peers[id] = true
			_, _ = w.Write([]byte(`{"sdp":"test answer"}`))
		case http.MethodDelete:
			delete(peers, id)
			sfu.removed <- r.URL.Path
			w.WriteHeader(http.StatusNoContent)
		case http.MethodPut:
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(sfu.server.Close)
	ca := filepath.Join(dir, "media.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: sfu.server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	sfu.config = config.MeetingsConfig{
		MediaTokenEnv: "TAYGA_TEST_COORDINATOR_MEDIA", MediaCAFile: ca,
		Nodes: []config.MeetingNodeConfig{{URL: sfu.server.URL, Capacity: 20}},
	}
	return sfu
}

func (sfu *coordinatorMediaFixture) checkGeneration(t *testing.T, room, boot string, generation int64) {
	t.Helper()
	sfu.mu.Lock()
	defer sfu.mu.Unlock()
	if sfu.room != room || sfu.incarnation != boot || sfu.generation != generation {
		t.Fatalf("SFU claim %s %s generation %d, want %s %s generation %d", sfu.room, sfu.incarnation, sfu.generation, room, boot, generation)
	}
}

// Real PostgreSQL state, mTLS routing and calendar edits. The SFU accepts
// synthetic offers and records requested disconnections. No media is sent.
func TestClusterGuestAdmissionAndRevocation(t *testing.T) {
	st, dsn := postgresfixture.Open(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	d := &cluster.Directory{DB: st.DB(), Timeout: 2 * time.Minute}
	must(d.Init(ctx))
	dir := t.TempDir()
	sfu := newCoordinatorMediaFixture(t, dir)
	cfg := config.Default()
	cfg.Storage = config.StorageConfig{Driver: "postgres", Postgres: config.PostgresConfig{DSN: dsn}}
	cfg.VKS = config.VKSConfig{Enabled: true, Provider: string(vks.ProviderSFU)}
	cfg.Cluster.MeetingRouting = true
	cfg.Meetings = sfu.config
	cfg.HTTP.PublicURL = "https://guest-meeting.test"
	cfg.Mailstore.Root = filepath.Join(dir, "mail")
	layer := auth.NewLayer(st, cfg.LDAP, cfg.MFA, cfg.OIDC)
	tenant, err := st.CreateTenant(ctx, "guest-test")
	must(err)
	domain, err := st.CreateDomain(ctx, tenant.ID, "guest-meeting.test")
	must(err)
	owner, err := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: "owner@guest-meeting.test", LocalPart: "owner", AuthSource: "local", Roles: storage.RoleUser, Enabled: true})
	must(err)
	authPair, err := layer.Tokens.IssueTokens(ctx, owner.ID)
	must(err)
	cal, err := st.EnsureCalendar(ctx, owner.ID, "default", "Calendar")
	must(err)
	// Calendar changes commit outside the cluster handler. Neither coordinator
	// can rely on a process-local RevokeGuests callback.
	workspace := httpapi.New(cfg, nil, st, layer, mailstore.New(cfg.Mailstore.Root), nil, nil)
	workspace.SetMeetings(&meetings.Service{})
	calendar := workspace.Handler()
	var eventID string
	edit := func(start time.Time, allow bool) *url.URL {
		t.Helper()
		method := "PUT"
		if eventID == "" {
			method = "POST"
		}
		body := fmt.Sprintf(`{"id":%q,"summary":"Review","start":%q,"end":%q,"create_video_meeting":%t,"allow_video_guests":%t}`, eventID, start.Format(time.RFC3339), start.Add(time.Hour).Format(time.RFC3339), eventID == "", allow)
		req := httptest.NewRequest(method, "/api/v1/calendar/calendars/"+cal.ID+"/events", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+authPair.AccessToken)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		calendar.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("calendar %s status %d: %s", method, w.Code, w.Body)
		}
		var response struct {
			ID   string `json:"id"`
			Link string `json:"video_meeting_url"`
		}
		must(json.Unmarshal(w.Body.Bytes(), &response))
		eventID = response.ID
		u, e := url.Parse(response.Link)
		must(e)
		return u
	}
	now := time.Now().UTC()
	link := edit(now.Add(time.Hour), true)
	room := link.Query().Get("room")
	roomID, err := uuid.Parse(strings.TrimPrefix(room, "tms-"))
	must(err)
	invite := strings.TrimPrefix(link.Fragment, "guest=")
	if len(invite) != 43 {
		t.Fatal("missing invitation")
	}

	issue := testClusterCertificates(t)
	type coordinator struct {
		node   cluster.Node
		server *httptest.Server
		svc    *meetings.Service
		api    *httpapi.Server
	}
	start := func(name string) coordinator {
		t.Helper()
		b := httptest.NewUnstartedServer(nil)
		n := cluster.Node{ID: name, Incarnation: uuid.NewString(), URL: "https://" + b.Listener.Addr().String(), Capacity: 1, State: "starting"}
		srvTLS, _, e := cluster.LoadTLS(issue(name))
		must(e)
		b.TLS = srvTLS
		must(d.Register(ctx, n))
		c := *cfg
		c.Cluster.NodeID, c.Cluster.Endpoint, c.Cluster.Role, c.Cluster.MeetingRooms = name, n.URL, "backend", 1
		authn := auth.NewLayer(st, c.LDAP, c.MFA, c.OIDC)
		service, e := meetings.Start(ctx, c.Meetings)
		must(e)
		t.Cleanup(service.Close)
		api := httpapi.New(&c, nil, st, authn, nil, nil, nil)
		api.SetMeetings(service)
		guard := cluster.HTTPBackend{Directory: d, Node: n, Frontends: map[string]bool{"guest-front": true},
			Account: func(r *http.Request) (string, error) { return dynamicAccount(&c, authn, r) }, Meeting: clusterMeetingResolver(&c, authn)}
		b.Config.Handler, e = guard.Handler(api.DurableMeetingHandler(d.DB))
		must(e)
		must(d.RegisterCoordinator(ctx, n, name, 1))
		b.StartTLS()
		t.Cleanup(b.Close)
		must(d.Activate(ctx, n.ID, n.Incarnation))
		return coordinator{n, b, service, api}
	}
	first := start("guest-a")
	_, frontTLS, err := cluster.LoadTLS(issue("guest-front"))
	must(err)
	front := cluster.HTTPFrontend{Directory: d, TLS: frontTLS, Account: func(r *http.Request) (string, error) { return dynamicAccount(cfg, layer, r) }, Meeting: clusterMeetingResolver(cfg, layer)}
	proxy, err := front.Handler()
	must(err)
	client := httptest.NewServer(auth.AndroidWorkspace(layer.Store, clusterMeetingPages(proxy)))
	t.Cleanup(client.Close)
	client.Client().Timeout = 8 * time.Second
	// Follow the calendar link against this frontend. Only coordinators
	// are available. The HTTP client must preserve the fragment locally
	// and the frontend must deliver the guest entry point without a redirect.
	frontURL, err := url.Parse(client.URL)
	must(err)
	guestURL := *link
	guestURL.Scheme, guestURL.Host = frontURL.Scheme, frontURL.Host
	page, err := client.Client().Get(guestURL.String())
	must(err)
	html, err := io.ReadAll(page.Body)
	page.Body.Close()
	must(err)
	if page.StatusCode != http.StatusOK || page.Request.URL.Path != "/meeting" ||
		page.Request.URL.Fragment != "guest="+invite || page.Request.URL.Query().Get("room") != room ||
		page.Header.Get("Referrer-Policy") != "no-referrer" || !bytes.Contains(html, []byte(`id="meeting-guest-page"`)) ||
		bytes.Contains(html, []byte(invite)) {
		t.Fatal("calendar guest URL did not return the guest page")
	}
	const browser = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	send := func(role, method, suffix, body string, want int, result any) {
		t.Helper()
		r, e := http.NewRequestWithContext(ctx, method, client.URL+"/api/v1/vks/"+role+"/"+room+suffix, strings.NewReader(body))
		must(e)
		r.Header.Set("Content-Type", "application/json")
		if role == "guest" {
			r.Header.Set("X-Tayga-Guest-Invite", invite)
			r.Header.Set("X-Tayga-Guest-Session", browser)
		} else {
			r.Header.Set("Authorization", "Bearer "+authPair.AccessToken)
		}
		if suffix == "/join" {
			r.Header.Set("Idempotency-Key", "guest-test-join")
		}
		res, e := client.Client().Do(r)
		must(e)
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("%s %s%s got %d, want %d", method, role, suffix, res.StatusCode, want)
		}
		if result != nil {
			must(json.NewDecoder(res.Body).Decode(result))
		}
	}
	send("guest", "GET", "", "", 200, nil)
	send("guest", "POST", "/waiting", `{"name":"Guest"}`, 403, nil)
	pool, err := d.Coordinators(ctx)
	must(err)
	if len(pool) != 1 || pool[0].Rooms != 0 {
		t.Fatal("preview or early admission consumed a room")
	}
	edit(now, true)
	send("guest", "POST", "/waiting", `{"name":"Guest"}`, 200, nil)
	send("guest", "POST", "/join", "", 403, nil)
	var host, guest, replay meetings.Join
	send("sfu", "POST", "/join", "", 201, &host)
	hostPeer := "/participants/" + host.Session
	send("sfu", "POST", hostPeer+"/offer", `{"sdp":"test offer"}`, 200, nil)
	sfu.checkGeneration(t, roomID.String(), first.node.Incarnation, 1)
	var state meetings.State
	send("sfu", "POST", hostPeer+"/state", "{}", 200, &state)
	if len(state.WaitingGuests) != 1 || !host.CanModerateGuests {
		t.Fatal("host cannot see lobby")
	}
	admit := "/waiting/" + state.WaitingGuests[0].ID
	send("sfu", "POST", admit, `{"decision":"admitted"}`, 204, nil)

	// A fenced change of coordinator between admission and join must keep
	// both the admission decision and the existing moderator session.
	spare := start("guest-b")
	first.server.Close()
	first.svc.Close()
	must(d.Fence(ctx, first.node.ID, first.node.Incarnation, "fixture: first coordinator stopped"))
	var result struct {
		Status meetings.LobbyStatus `json:"status"`
	}
	send("guest", "GET", "/waiting", "", 200, &result)
	if result.Status != meetings.LobbyAdmitted {
		t.Fatal("lost waiting-room decision")
	}
	// No new offer yet. A lobby read alone must have raised the SFU's
	// generation floor before returning the restored admission decision.
	sfu.checkGeneration(t, roomID.String(), spare.node.Incarnation, 2)
	old := meetingmedia.Client{Origin: sfu.server.URL, Token: coordinatorMediaToken, HTTP: sfu.server.Client(), Generation: 1, Incarnation: first.node.Incarnation}
	for _, gen := range []int64{1, 2} {
		old.Generation = gen
		if err := old.Call(ctx, http.MethodDelete, roomID.String()+"/peers/"+host.Session, nil, nil); !errors.Is(err, meetingmedia.ErrGeneration) {
			t.Fatalf("old coordinator could delete host with generation %d: %v", gen, err)
		}
	}
	rooms := spare.svc.ClusterRooms(d.DB, d.Timeout, false, 0, spare.api.ClusterGuestInvites)
	stale := meetings.CommandRoute{Tenant: tenant.ID, Room: roomID.String(), Node: first.node.ID, Incarnation: first.node.Incarnation, Generation: 1}
	if err := rooms.Run(ctx, stale, "", func(*meetings.Service) { t.Error("executed stale command") }); err == nil {
		t.Fatal("fenced coordinator retained database ownership")
	}
	send("sfu", "POST", admit, `{"decision":"admitted"}`, 204, nil)
	send("guest", "POST", "/join", "", 201, &guest)
	send("guest", "POST", "/join", "", 201, &replay)
	if replay.Session != guest.Session || guest.Session == "" || guest.Session == host.Session || guest.Slot == host.Slot || guest.CanModerateGuests {
		t.Fatal("incorrect guest identity after resume")
	}
	peer := "/participants/" + guest.Session
	send("guest", "POST", peer+"/offer", `{"sdp":"test offer"}`, 200, nil)
	send("sfu", "POST", hostPeer+"/state", "{}", 200, &state)
	if len(state.Participants) != 2 {
		t.Fatal("host and guest did not survive takeover")
	}
	var generation int
	var raw []byte
	must(d.DB.QueryRowContext(ctx, `SELECT generation,snapshot FROM dynamic_cluster_meeting_state WHERE tenant_id=$1 AND room_id=$2`, tenant.ID, roomID.String()).Scan(&generation, &raw))
	if generation != 2 || bytes.Contains(raw, []byte(invite)) || bytes.Contains(raw, []byte(browser)) {
		t.Fatal("incorrect generation or raw guest credentials persisted")
	}
	t.Log("guest approved before coordinator shutdown joined generation 2 once, host session retained")

	// Trigger maintenance in an idle room without waiting for a real timer.
	edit(now, false)
	send("guest", "POST", peer+"/state", "{}", 404, nil)
	_, err = d.DB.ExecContext(ctx, `UPDATE dynamic_cluster_meeting_state SET next_check=clock_timestamp() WHERE tenant_id=$1 AND room_id=$2`, tenant.ID, roomID.String())
	must(err)
	must(rooms.Sweep(ctx, spare.node.ID, spare.node.Incarnation))
	select {
	case path := <-sfu.removed:
		if path != meetingmedia.Path+roomID.String()+"/peers/"+guest.Session {
			t.Fatal("revocation disconnected wrong participant")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("idle room did not revoke guest on SFU")
	}
	send("sfu", "POST", hostPeer+"/state", "{}", 200, &state)
	if len(state.Participants) != 1 || state.Participants[0].ID != host.Session {
		t.Fatal("revocation affected host or retained guest")
	}
	t.Log("calendar revocation rejected further requests and disconnected only the guest on the synthetic SFU")
}
