package topology

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestStandaloneUsesActualListenerState(t *testing.T) {
	cfg := config.Default()
	cfg.HTTP.TLSListen = ""
	cfg.SMTP.MX = ""
	cfg.SMTP.Submission = ""
	cfg.SMTP.SMTPS = ""
	cfg.IMAP.Listen = ""
	cfg.IMAP.IMAPS = ""
	cfg.POP3.Listen = ""
	cfg.POP3.POP3S = ""
	cfg.ManageSieve.Listen = ""
	listener, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	cfg.HTTP.Listen = listener.Addr().String()
	p := New(cfg, nil, "")
	ctx, cancel := context.WithCancel(context.Background())
	p.Start(ctx)
	defer cancel()
	snap, e := p.Snapshot(ctx)
	if e != nil || snap.Mode != "standalone" || snap.Total != 1 || snap.Up != 1 {
		t.Fatal(snap, e)
	}
	state := func(s Snapshot, name string) string {
		for _, service := range s.Nodes[0].Services {
			if service.Name == name {
				return service.State
			}
		}
		return ""
	}
	if state(snap, "http") != "listening" || state(snap, "smtp") != "disabled" {
		t.Fatal(snap)
	}
	listener.Close()
	snap, e = p.Snapshot(ctx)
	if e != nil || state(snap, "http") != "error" {
		t.Fatal("configured listener reported as healthy", snap, e)
	}
	cancel()
	snap, e = p.Snapshot(context.Background())
	if e != nil || snap.Up != 0 || snap.Nodes[0].State != "stopped" {
		t.Fatal(snap, e)
	}
}
func TestClusterObservationsRespectEpochFreshnessAndOwners(t *testing.T) {
	st, _ := postgresfixture.Open(t)
	ctx := context.Background()
	directory := &cluster.Directory{DB: st.DB()}
	if e := directory.Init(ctx); e != nil {
		t.Fatal(e)
	}
	cfg := config.Default()
	cfg.Cluster.Role = "frontend"
	boots := map[string]string{}
	for _, id := range []string{"a", "b", "missing"} {
		boot := uuid.NewString()
		boots[id] = boot
		if e := directory.Register(ctx, cluster.Node{ID: id, Incarnation: boot, URL: "https://" + id + ":8443", Capacity: 1}); e != nil {
			t.Fatal(e)
		}
	}
	if e := directory.Fence(ctx, "b", boots["b"], "test: VM confirmed off"); e != nil {
		t.Fatal(e)
	}
	services, _ := json.Marshal([]Service{{"smtp", "listening", "tcp"}, {"files", "active", "owner"}, {"workspace", "active", "owner"}})
	insert := func(id, role, boot string) {
		t.Helper()
		if _, e := st.DB().Exec(`INSERT INTO runtime_observations(node_id,role,incarnation,hostname,state,services) VALUES($1,$2,$3,'test-vm','running',$4)`, id, role, boot, string(services)); e != nil {
			t.Fatal(e)
		}
	}
	insert("a", "backend", boots["a"])
	insert("b", "backend", boots["b"])
	insert("front", "frontend", uuid.NewString())
	if _, e := st.DB().Exec(`INSERT INTO dynamic_cluster_accounts(account_id,node_id,incarnation,generation) VALUES('service:files','a',$1,1)`, boots["a"]); e != nil {
		t.Fatal(e)
	}
	p := New(cfg, st.DB(), "")
	snap, e := p.Snapshot(ctx)
	if e != nil || snap.Total != 4 || snap.Up != 3 {
		t.Fatal(snap, e)
	}
	nodes := map[string]Node{}
	for _, n := range snap.Nodes {
		nodes[n.ID] = n
	}
	if nodes["b"].State != "fenced" || nodes["b"].Services[0].State != "unknown" || nodes["missing"].Fresh {
		t.Fatal("stale services claimed healthy", snap)
	}
	if nodes["a"].Services[1].State != "active" || nodes["a"].Services[2].State != "standby" {
		t.Fatal("service ownership ignored", nodes["a"])
	}
	if _, e = st.DB().Exec(`UPDATE runtime_observations SET observed_at=clock_timestamp()-interval '31 seconds' WHERE role='frontend'`); e != nil {
		t.Fatal(e)
	}
	snap, e = p.Snapshot(ctx)
	if e != nil || snap.Up != 2 {
		t.Fatal(snap, e)
	}
	if _, e = st.DB().Exec(`UPDATE runtime_observations SET incarnation=$1 WHERE node_id='a'`, uuid.NewString()); e != nil {
		t.Fatal(e)
	}
	snap, e = p.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	for _, n := range snap.Nodes {
		if n.ID == "a" && (n.Fresh || n.Services[0].State != "unknown") {
			t.Fatal("old boot reused", n)
		}
	}
	var count int
	if e = st.DB().QueryRow(`SELECT COUNT(*) FROM dynamic_cluster_accounts`).Scan(&count); e != nil || count != 1 {
		t.Fatal("observation changed ownership", count, e)
	}
}
func TestFrontendPublishesAndStopsWithoutOwnershipAssignments(t *testing.T) {
	st, _ := postgresfixture.Open(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := &cluster.Directory{DB: st.DB()}
	if e := d.Init(ctx); e != nil {
		t.Fatal(e)
	}
	cfg := config.Default()
	cfg.Cluster.Role = "frontend"
	cfg.Cluster.NodeID = "front-observer"
	p := New(cfg, st.DB(), "")
	p.Start(ctx)
	waitState := func(state string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			var got string
			e := st.DB().QueryRow(`SELECT state FROM runtime_observations WHERE node_id='front-observer'`).Scan(&got)
			if e == nil && got == state {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal(state, got, e)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitState("running")
	cancel()
	waitState("stopped")
	var count int
	if e := st.DB().QueryRow(`SELECT COUNT(*) FROM dynamic_cluster_accounts`).Scan(&count); e != nil || count != 0 {
		t.Fatal(count, e)
	}
}

func TestRuntimeServiceProbeOverridesConfiguration(t *testing.T) {
	cfg := config.Default()
	cfg.Mattermost.Enabled = true
	p := New(cfg, nil, "")
	ready := true
	p.SetProbe("mattermost", func() string {
		if ready {
			return "active"
		}
		return "error"
	})
	check := func(expected string) {
		t.Helper()
		snapshot, err := p.Snapshot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, service := range snapshot.Nodes[0].Services {
			if service.Name == "mattermost" {
				if service.State != expected || service.Check != "runtime" {
					t.Fatal(service)
				}
				return
			}
		}
		t.Fatal("service missing")
	}
	check("active")
	ready = false
	check("error")
}
