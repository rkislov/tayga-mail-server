package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
	"github.com/tayga/tms/internal/vks"
)

// Exercise the real bootstrap, directory registration, TLS guards and dispatch.
// The host and invited user reserve slots. Neither negotiates a media stream.
func TestDynamicMeetingCoordinatorWithoutWorkspace(t *testing.T) {
	st, dsn := postgresfixture.Open(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	d := &cluster.Directory{DB: st.DB()}
	must(d.Init(ctx))
	issue := testClusterCertificates(t)
	root := t.TempDir()
	t.Chdir(root)
	sfu := newCoordinatorMediaFixture(t, root)
	must(os.WriteFile(filepath.Join(root, ".cluster-volume-id"), []byte("meetings-test"), 0600))
	address := func() string { return fmt.Sprintf("127.0.0.1:%d", freePorts(t, 1)) }
	start := func(role, id string, rooms int) (*config.Config, func()) {
		t.Helper()
		c := config.Default()
		c.Storage = config.StorageConfig{Driver: "postgres", Postgres: config.PostgresConfig{DSN: dsn}}
		c.Mailstore.Root = filepath.Join(root, "mail")
		c.Log.File = filepath.Join(root, id+".log")
		c.Server.SecretsKey = "meetings-test-shared-key"
		c.HTTP.Listen, c.HTTP.TLSListen = "", ""
		c.SMTP.MX, c.SMTP.Submission, c.SMTP.SMTPS = "", "", ""
		c.IMAP.Listen, c.IMAP.IMAPS, c.POP3.Listen, c.POP3.POP3S, c.ManageSieve.Listen = "", "", "", "", ""
		cert, key, ca := issue(id)
		c.TLS = config.TLSConfig{CertFile: cert, KeyFile: key, CertsDir: filepath.Join(root, id+"-certs")}
		c.VKS = config.VKSConfig{Enabled: true, Provider: string(vks.ProviderSFU)}
		c.Meetings = sfu.config
		c.Cluster = config.ClusterConfig{
			Role: role, NodeID: id, VolumeID: "meetings-test", BasePort: freePorts(t, 10),
			CertFile: cert, KeyFile: key, CAFile: ca, Frontends: []string{"frontend"},
			MeetingRouting: true, MeetingRooms: rooms, MeetingSite: "dc1",
		}
		if role == "frontend" {
			c.HTTP.Listen = address()
		} else {
			c.Cluster.Listen = address()
			c.Cluster.Endpoint = "https://" + c.Cluster.Listen
		}
		must(c.Validate())
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- runDynamicCluster(runCtx, c) }()
		stop := sync.OnceFunc(func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("%s stopped with error: %v", id, err)
				}
			case <-time.After(10 * time.Second):
				t.Errorf("%s did not stop", id)
			}
		})
		t.Cleanup(stop)
		return c, stop
	}
	wait := func(ready func() bool) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for !ready() {
			if time.Now().After(deadline) {
				t.Fatal("dynamic meeting runtime startup timed out")
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	_, stopWorkspace := start("backend", "workspace", 0)
	front, _ := start("frontend", "frontend", 0)
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	base := "http://" + front.HTTP.Listen
	wait(func() bool {
		resp, err := client.Get(base + "/readyz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	ws, err := d.Resolve(ctx, workspaceKey)
	must(err)
	if ws.NodeID != "workspace" {
		t.Fatalf("unexpected workspace owner: %v", ws)
	}
	_, stopCoordinator := start("backend", "coordinator", 1)
	wait(func() bool {
		nodes, err := d.Coordinators(ctx)
		must(err)
		return len(nodes) == 1 && nodes[0].NodeID == "coordinator" && nodes[0].State == "ready"
	})
	tenant, err := st.CreateTenant(ctx, "meetings")
	must(err)
	domain, err := st.CreateDomain(ctx, tenant.ID, "meetings.test")
	must(err)
	layer := auth.NewLayer(st, front.LDAP, front.MFA, front.OIDC)
	token := func(name string) string {
		t.Helper()
		u, err := st.CreateUser(ctx, &storage.User{
			TenantID: tenant.ID, DomainID: domain.ID, LocalPart: name, Email: name + "@" + domain.Name,
			Enabled: true, AuthSource: "local", Roles: storage.RoleUser,
		})
		must(err)
		pair, err := layer.Tokens.IssueTokens(ctx, u.ID)
		must(err)
		return pair.AccessToken
	}
	host, peer := token("host"), token("peer")
	request := func(method, path, token, body, key string, status int, result any) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, base+"/api/v1/vks/"+path, strings.NewReader(body))
		must(err)
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		must(err)
		defer resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatalf("%s %s: %s, expected %d", method, path, resp.Status, status)
		}
		if result != nil {
			must(json.NewDecoder(resp.Body).Decode(result))
		}
	}
	post := func(path, token, body string, status int, result any) {
		t.Helper()
		request("POST", path, token, body, "retry", status, result)
	}
	var room vks.Meeting
	post("meetings", host, `{"title":"Test","participants":["peer@meetings.test"]}`, http.StatusCreated, &room)
	join := "sfu/" + room.Room + "/join"
	var a, b meetings.Join
	post(join, host, "{}", http.StatusCreated, &a)
	coordinators, err := d.Coordinators(ctx)
	must(err)
	if len(coordinators) != 1 || coordinators[0].NodeID != "coordinator" || coordinators[0].Rooms != 1 {
		t.Fatalf("unexpected placement: %+v", coordinators)
	}
	stopWorkspace()
	// Expire the stopped node's heartbeat without a fence. The surviving
	// backend must handle SFU traffic without taking over workspace.
	_, err = st.DB().ExecContext(ctx, `UPDATE dynamic_cluster_nodes SET heartbeat=clock_timestamp()-interval '10 minutes' WHERE node_id=$1 AND incarnation=$2`, ws.NodeID, ws.Incarnation)
	must(err)
	if _, err = d.Resolve(ctx, workspaceKey); !errors.Is(err, cluster.ErrUnavailable) {
		t.Fatalf("workspace should be unavailable until fenced: %v", err)
	}
	var same vks.Meeting
	post("meetings", host, `{"title":"Test","participants":["peer@meetings.test"]}`, http.StatusCreated, &same)
	if same.Room != room.Room {
		t.Fatal("a retried create produced a second link")
	}
	post("meetings", host, `{"title":"Changed"}`, http.StatusConflict, nil)
	var extra vks.Meeting
	request("POST", "meetings", host, `{"title":"Another meeting"}`, "new", http.StatusCreated, &extra)
	var list struct {
		Meetings []vks.Meeting `json:"meetings"`
	}
	request("GET", "meetings", host, "", "", http.StatusOK, &list)
	if extra.Room == room.Room || len(list.Meetings) != 2 {
		t.Fatalf("expected two distinct meetings, found %d", len(list.Meetings))
	}
	t.Log("create, retry with same payload, reject different payload and list succeeded with workspace stopped")
	entry := base + "/?app=vks&room=" + room.Room
	for _, path := range []string{entry, base + "/meeting?room=" + room.Room, base + "/assets/app.js", base + "/api/v1/me"} {
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
		must(e)
		if strings.HasSuffix(path, "/me") {
			req.Header.Set("Authorization", "Bearer "+host)
			req.Header.Set("Referer", entry)
		}
		resp, e := client.Do(req)
		must(e)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("meeting entry %s without workspace: %s", path, resp.Status)
		}
	}
	t.Log("both meeting pages, application JS and authenticated profile available without workspace")
	// Browsers first resolve the provider, then join through the SFU API.
	var link vks.Meeting
	post("join/"+room.Room, peer, "", http.StatusOK, &link)
	if link.Provider != vks.ProviderSFU || link.Room != room.Room {
		t.Fatalf("unexpected link resolution: %q, %q", link.Provider, link.Room)
	}
	post(join, peer, "{}", http.StatusCreated, &b)
	if a.Room.ID != room.Room || b.Room.ID != room.Room || a.Slot != 0 || b.Slot != 1 ||
		a.Session == "" || b.Session == "" || a.Session == b.Session {
		t.Fatalf("expected the original room to retain both users, got slots %d/%d", a.Slot, b.Slot)
	}
	t.Log("existing link and second join succeeded after the workspace owner stopped")

	// A replacement must wait for isolation of this exact boot. Preserve
	// reservations, including sessions that have not sent their SDP offer yet.
	start("backend", "spare", 1)
	var spare string
	wait(func() bool {
		pool, err := d.Coordinators(ctx)
		must(err)
		if len(pool) != 2 || pool[1].NodeID != "spare" || pool[1].State != "ready" {
			return false
		}
		spare = pool[1].Incarnation
		return true
	})
	stopCoordinator()
	old := coordinators[0]
	_, err = st.DB().ExecContext(ctx, `UPDATE dynamic_cluster_nodes SET heartbeat=clock_timestamp()-interval '10 minutes' WHERE node_id=$1 AND incarnation=$2`, old.NodeID, old.Incarnation)
	must(err)
	post(join, host, "{}", http.StatusServiceUnavailable, nil)
	must(d.Fence(ctx, old.NodeID, old.Incarnation, "fixture: old coordinator has terminated"))
	stale := "sfu/" + room.Room + "/participants/" + a.Session + "/state"
	post(stale, host, "{}", http.StatusNotFound, nil)
	var rejoined meetings.Join
	post(join, host, "{}", http.StatusCreated, &rejoined)
	if rejoined.Room.ID != room.Room || rejoined.Session != a.Session || rejoined.Session == "" || rejoined.Slot != 0 {
		t.Fatal("expected original session and slot on the replacement")
	}
	request("POST", join, host, "{}", "different", http.StatusConflict, nil)
	post(join, peer, "{}", http.StatusCreated, &rejoined)
	if rejoined.Session != b.Session || rejoined.Slot != b.Slot {
		t.Fatal("lost invited peer")
	}
	// State is not ready before the SDP offer.
	post(stale, host, "{}", http.StatusNotFound, nil)
	var nodeID string
	var generation int
	must(st.DB().QueryRowContext(ctx, `SELECT node_id,generation FROM dynamic_cluster_meetings WHERE tenant_id=$1 AND NOT released`, tenant.ID).Scan(&nodeID, &generation))
	if nodeID != "spare" || generation != 2 {
		t.Fatalf("bad replacement: %s generation %d", nodeID, generation)
	}
	// No SDP was sent. Seats alone require an acknowledgement on takeover.
	roomID, err := uuid.Parse(strings.TrimPrefix(room.Room, "tms-"))
	must(err)
	sfu.checkGeneration(t, roomID.String(), spare, 2)
	block := "sfu/" + room.Room + "/bans/" + b.Session
	post(block, peer, "", http.StatusNotFound, nil)
	post(block, host, "", http.StatusNoContent, nil)
	post(block, host, "", http.StatusNoContent, nil)
	post(join, peer, "{}", http.StatusNotFound, nil)
	request("DELETE", block, host, "", "", http.StatusNoContent, nil)
	post(join, peer, "{}", http.StatusCreated, &rejoined)
	if rejoined.Session == b.Session {
		t.Fatal("unban reactivated the closed session")
	}
	request("DELETE", "sfu/"+room.Room, peer, "", "", http.StatusNotFound, nil)
	request("DELETE", "sfu/"+room.Room, host, "", "", http.StatusNoContent, nil)
	post(join, peer, "{}", http.StatusNotFound, nil)
	var held int
	must(st.DB().QueryRowContext(ctx, "SELECT count(*) FROM dynamic_cluster_sfu_reservations WHERE tenant_id=$1", tenant.ID).Scan(&held))
	if held != 0 {
		t.Fatal("unnegotiated reservations not released on end")
	}
	t.Log("unfenced takeover refused, both sessions and slots restored on generation 2, only owner could end the meeting")
}
