// Package topology exposes runtime observations, never ownership or fencing proof.
package topology

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/config"
)

type Service struct {
	Name  string `json:"name"`
	State string `json:"state"`
	Check string `json:"check"`
}
type Node struct {
	ID         string    `json:"id"`
	Role       string    `json:"role"`
	Hostname   string    `json:"hostname"`
	State      string    `json:"state"`
	Alive      bool      `json:"alive"`
	Fresh      bool      `json:"fresh"`
	ObservedAt time.Time `json:"observed_at"`
	AgeSeconds float64   `json:"age_seconds"`
	Services   []Service `json:"services"`
	boot       string
}
type Snapshot struct {
	Mode       string    `json:"mode"`
	Available  bool      `json:"available"`
	ObservedAt time.Time `json:"observed_at"`
	Total      int       `json:"total"`
	Up         int       `json:"up"`
	Nodes      []Node    `json:"nodes"`
}
type Provider struct {
	cfg                  *config.Config
	db                   *sql.DB
	id, boot, host, role string
	mu                   sync.Mutex
	states               map[string]string
	checks               map[string]func() string
	ctx                  context.Context
}

func New(cfg *config.Config, db *sql.DB, boot string) *Provider {
	host, _ := os.Hostname()
	if host == "" {
		host = cfg.Server.Hostname
	}
	role := cfg.Cluster.Role
	if role == "" {
		role = "standalone"
		if cfg.HA.Mode != "" && cfg.HA.Mode != "none" {
			role = "server"
		}
	}
	id := cfg.Cluster.NodeID
	if id == "" {
		id = host
		if role != "standalone" {
			id = role + "@" + host + ":" + cfg.HTTP.Listen + ":" + cfg.HTTP.TLSListen
		}
	}
	if role == "server" && cfg.HA.NodeID != "" {
		id = cfg.HA.NodeID
	}
	if boot == "" {
		boot = uuid.NewString()
	}
	return &Provider{cfg: cfg, db: db, id: id, boot: boot, host: host, role: role, states: map[string]string{}}
}
func (p *Provider) Mode() string {
	if p.role == "standalone" {
		return "standalone"
	}
	return "cluster"
}
func (p *Provider) Set(service, state string) { p.mu.Lock(); p.states[service] = state; p.mu.Unlock() }
func (p *Provider) SetProbe(name string, check func() string) {
	p.mu.Lock()
	if p.checks == nil {
		p.checks = map[string]func() string{}
	}
	p.checks[name] = check
	p.mu.Unlock()
}
func (p *Provider) Start(ctx context.Context) {
	p.mu.Lock()
	p.ctx = ctx
	p.mu.Unlock()
	if p.Mode() == "standalone" {
		return
	}
	go func() {
		registered := false
		publish := func(state string) {
			deadline, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			data, _ := json.Marshal(p.services(deadline))
			var err error
			if !registered {
				_, err = p.db.ExecContext(deadline, `INSERT INTO runtime_observations(node_id,role,incarnation,hostname,state,services,observed_at) VALUES($1,$2,$3,$4,$5,$6,clock_timestamp()) ON CONFLICT(node_id,role) DO UPDATE SET incarnation=EXCLUDED.incarnation,hostname=EXCLUDED.hostname,state=EXCLUDED.state,services=EXCLUDED.services,observed_at=EXCLUDED.observed_at`, p.id, p.role, p.boot, p.host, state, string(data))
				registered = err == nil
			} else {
				_, err = p.db.ExecContext(deadline, `UPDATE runtime_observations SET state=$4,services=$5,observed_at=clock_timestamp() WHERE node_id=$1 AND role=$2 AND incarnation=$3`, p.id, p.role, p.boot, state, string(data))
			}
			if err != nil && ctx.Err() == nil {
				slog.Warn("runtime observation failed", "node", p.id, "role", p.role, "error", err)
			}
		}
		publish("running")
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		defer func() {
			deadline, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, _ = p.db.ExecContext(deadline, `UPDATE runtime_observations SET state='stopped',observed_at=clock_timestamp() WHERE node_id=$1 AND role=$2 AND incarnation=$3`, p.id, p.role, p.boot)
		}()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				publish("running")
			}
		}
	}()
}
func (p *Provider) services(ctx context.Context) []Service {
	cfg := p.cfg
	addresses := map[string]string{"http": cfg.HTTP.Listen, "https": cfg.HTTP.TLSListen, "smtp": cfg.SMTP.MX, "submission": cfg.SMTP.Submission, "smtps": cfg.SMTP.SMTPS, "imap": cfg.IMAP.Listen, "imaps": cfg.IMAP.IMAPS, "pop3": cfg.POP3.Listen, "pop3s": cfg.POP3.POP3S, "managesieve": cfg.ManageSieve.Listen}
	if p.role == "backend" {
		addresses = map[string]string{"cluster_transport": cfg.Cluster.Listen}
		offset := 1
		if cfg.Cluster.MailSharding {
			offset = 11
		}
		for i, name := range []string{"smtp", "submission", "smtps", "imap", "imaps", "pop3", "pop3s", "managesieve"} {
			addresses[name] = fmt.Sprintf("127.0.0.1:%d", cfg.Cluster.BasePort+offset+i)
		}

	}
	if !cfg.TLSEnabled() {
		for _, name := range []string{"https", "smtps", "imaps", "pop3s"} {
			if _, ok := addresses[name]; ok {
				addresses[name] = ""
			}
		}
	}
	result := make([]Service, 0, len(addresses)+4)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for name, address := range addresses {
		wg.Add(1)
		go func() {
			defer wg.Done()
			state := "disabled"
			if address != "" {
				host, port, err := net.SplitHostPort(address)
				if host == "" || host == "0.0.0.0" || host == "::" {
					host = "localhost"
				}
				if err == nil {
					conn, e := (&net.Dialer{Timeout: 250 * time.Millisecond}).DialContext(ctx, "tcp", net.JoinHostPort(host, port))
					if e == nil {
						state = "listening"
						conn.Close()
					} else {
						state = "error"
					}
				} else {
					state = "unknown"
				}
			}
			mu.Lock()
			result = append(result, Service{name, state, "tcp"})
			mu.Unlock()
		}()
	}
	wg.Wait()
	if p.role != "frontend" {
		state := "disabled"
		if cfg.Mattermost.Enabled {
			state = "enabled"
		}
		result = append(result, Service{"mattermost", state, "configuration"})
	}
	if p.role == "backend" {
		result = append(result, Service{"workspace", "standby", "owner"})
		if cfg.Cluster.MailSharding {
			result = append(result, Service{"files", "standby", "owner"})
		}
	}
	if p.db != nil {
		check, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		var one int
		state := "reachable"
		if err := p.db.QueryRowContext(check, `SELECT 1`).Scan(&one); err != nil {
			state = "error"
		}
		cancel()
		result = append(result, Service{"database", state, "sql"})
	}
	p.mu.Lock()
	for i := range result {
		if state, ok := p.states[result[i].Name]; ok {
			result[i].State = state
		}
	}
	checks := map[string]func() string{}
	for name, check := range p.checks {
		checks[name] = check
	}
	p.mu.Unlock()
	for i := range result {
		if check, ok := checks[result[i].Name]; ok {
			result[i].State = check()
			result[i].Check = "runtime"
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}
func (p *Provider) Snapshot(ctx context.Context) (Snapshot, error) {
	out := Snapshot{Mode: p.Mode(), ObservedAt: time.Now().UTC(), Nodes: []Node{}}
	if out.Mode == "standalone" {
		services := p.services(ctx)
		state := "running"
		p.mu.Lock()
		if p.ctx != nil && p.ctx.Err() != nil {
			state = "stopped"
		}
		p.mu.Unlock()
		out.Available = true
		out.Total = 1
		if state == "running" {
			out.Up = 1
		}
		out.Nodes = []Node{{ID: p.id, Role: p.role, Hostname: p.host, State: state, Alive: state == "running", Fresh: true, ObservedAt: out.ObservedAt, Services: services}}
		return out, nil
	}
	if p.db == nil {
		return out, fmt.Errorf("topology unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tx, err := p.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if err = tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&out.ObservedAt); err != nil {
		return out, err
	}
	if _, err = tx.ExecContext(ctx, `SELECT set_config('statement_timeout','3s',true),set_config('idle_in_transaction_session_timeout','5s',true)`); err != nil {
		return out, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT node_id,role,incarnation,hostname,state,services,observed_at FROM runtime_observations ORDER BY role,node_id`)
	if err != nil {
		return out, err
	}
	nodes := map[string]*Node{}
	for rows.Next() {
		var n Node
		var data string
		if err = rows.Scan(&n.ID, &n.Role, &n.boot, &n.Hostname, &n.State, &data, &n.ObservedAt); err != nil {
			rows.Close()
			return out, err
		}
		if err = json.Unmarshal([]byte(data), &n.Services); err != nil {
			rows.Close()
			return out, err
		}
		n.AgeSeconds = max(0, out.ObservedAt.Sub(n.ObservedAt).Seconds())
		n.Fresh = n.AgeSeconds <= 30
		n.Alive = n.Fresh && n.State == "running"
		if !n.Fresh {
			n.State = "unreachable"
		}
		nodes[n.Role+":"+n.ID] = &n
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	timeout := p.cfg.Cluster.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	owners := map[string]string{}
	knownBackends := map[string]bool{}
	if p.cfg.Cluster.Role != "" {
		rows, err = tx.QueryContext(ctx, `SELECT node_id,incarnation,state,heartbeat FROM dynamic_cluster_nodes`)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var id, boot, state string
			var heartbeat time.Time
			if err = rows.Scan(&id, &boot, &state, &heartbeat); err != nil {
				rows.Close()
				return out, err
			}
			knownBackends[id] = true
			n := nodes["backend:"+id]
			if n == nil {
				n = &Node{ID: id, Role: "backend", Services: []Service{{"cluster_transport", "unknown", "tcp"}, {"files", "unknown", "owner"}, {"workspace", "unknown", "owner"}}}
				nodes["backend:"+id] = n
			}
			stopped := n.State == "stopped" && n.boot == boot
			n.Alive = state != "fenced" && heartbeat.After(out.ObservedAt.Add(-timeout)) && !stopped
			if n.boot != boot {
				n.Fresh = false
			}
			n.boot = boot
			n.State = state
			if stopped && state != "fenced" {
				n.State = "stopped"
			} else if !n.Alive && state != "fenced" {
				n.State = "unreachable"
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, err
		}
		rows, err = tx.QueryContext(ctx, `SELECT account_id,node_id,incarnation FROM dynamic_cluster_accounts WHERE account_id IN ('service:files','service:workspace')`)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var account, id, boot string
			if err = rows.Scan(&account, &id, &boot); err != nil {
				rows.Close()
				return out, err
			}
			owners[strings.TrimPrefix(account, "service:")] = id + ":" + boot
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, err
		}
	}
	for _, n := range nodes {
		if p.cfg.Cluster.Role != "" && n.Role == "backend" && !knownBackends[n.ID] {
			n.Alive = false
			n.State = "unknown"
		}
		for i := range n.Services {
			s := &n.Services[i]
			if !n.Fresh || !n.Alive {
				s.State = "unknown"
				if n.State == "stopped" {
					s.State = "stopped"
				}
				continue
			}
			if s.Check == "owner" {
				if owners[s.Name] != n.ID+":"+n.boot {
					s.State = "standby"
				} else if s.State == "standby" {
					s.State = "starting"
				}
			}
		}
		out.Nodes = append(out.Nodes, *n)
		if n.Alive {
			out.Up++
		}
	}
	sort.Slice(out.Nodes, func(i, j int) bool {
		if out.Nodes[i].Role == out.Nodes[j].Role {
			return out.Nodes[i].ID < out.Nodes[j].ID
		}
		return out.Nodes[i].Role < out.Nodes[j].Role
	})
	out.Total = len(out.Nodes)
	if err = tx.Commit(); err != nil {
		return out, err
	}
	out.Available = true
	return out, nil
}
