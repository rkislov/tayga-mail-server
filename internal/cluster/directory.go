// Package cluster implements the dynamic cluster directory. Account ownership
// outlives heartbeats: a missing node is not a fenced node.
package cluster

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/meetings"
)

var (
	ErrUnavailable = errors.New("cluster: owner unavailable; fencing required before reassignment")
	ErrStale       = errors.New("cluster: stale node incarnation or ownership generation")
	ErrConflict    = errors.New("cluster: live node identity already registered")
	ErrNotOwner    = errors.New("cluster: request belongs to another backend")
)

// Node identifies one process incarnation, not merely a reusable machine name.
type Node struct {
	ID          string    `json:"id"`
	Incarnation string    `json:"incarnation"`
	URL         string    `json:"url"`
	Capacity    int       `json:"capacity"`
	State       string    `json:"state"`
	Heartbeat   time.Time `json:"heartbeat"`
	Accounts    int64     `json:"accounts"`
}

// Route is a stable account assignment. Generation changes on every transfer.
type Route struct {
	Account     string `json:"account"`
	NodeID      string `json:"node_id"`
	Incarnation string `json:"incarnation"`
	Generation  int64  `json:"generation"`
	URL         string `json:"url"`
}

// Directory uses the writable PostgreSQL endpoint (including Patroni). It does
// not use advisory session locks, which disappear on PostgreSQL failover.
type Directory struct {
	DB      *sql.DB
	Timeout time.Duration
}

func (d *Directory) timeout() time.Duration {
	if d.Timeout <= 0 {
		return 30 * time.Second
	}
	return d.Timeout
}

// Init installs cluster metadata under a transaction lock. Call explicitly at
// provisioning time; frontend/backend credentials need not have DDL rights.
func (d *Directory) Init(ctx context.Context) error {
	tx, err := d.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS dynamic_cluster_nodes (
 node_id TEXT PRIMARY KEY, incarnation TEXT NOT NULL, endpoint TEXT NOT NULL,
 capacity INTEGER NOT NULL CHECK(capacity>0), state TEXT NOT NULL CHECK(state IN ('starting','ready','draining','fenced')),
 heartbeat TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE TABLE IF NOT EXISTS dynamic_cluster_accounts (
 account_id TEXT PRIMARY KEY, node_id TEXT NOT NULL REFERENCES dynamic_cluster_nodes(node_id),
 incarnation TEXT NOT NULL, generation BIGINT NOT NULL CHECK(generation>0)
);
CREATE INDEX IF NOT EXISTS dynamic_cluster_accounts_node ON dynamic_cluster_accounts(node_id);
CREATE TABLE IF NOT EXISTS dynamic_cluster_fences (
 fence_id TEXT PRIMARY KEY, node_id TEXT NOT NULL, incarnation TEXT NOT NULL,
 evidence TEXT NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX IF NOT EXISTS dynamic_cluster_fences_boot ON dynamic_cluster_fences(node_id,incarnation);
CREATE TABLE IF NOT EXISTS dynamic_cluster_rate_limits (
 scope TEXT NOT NULL, key_hash TEXT NOT NULL, hits BIGINT NOT NULL,
 expires_at TIMESTAMPTZ NOT NULL, PRIMARY KEY(scope,key_hash)
);
CREATE INDEX IF NOT EXISTS dynamic_cluster_rate_limits_expiry ON dynamic_cluster_rate_limits(expires_at);`+meetingSchema+meetings.ClusterStateSchema+meetings.ClusterCapacitySchema)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `ALTER TABLE dynamic_cluster_nodes DROP CONSTRAINT IF EXISTS dynamic_cluster_nodes_state_check; ALTER TABLE dynamic_cluster_nodes ADD CONSTRAINT dynamic_cluster_nodes_state_check CHECK(state IN ('starting','ready','draining','fenced'))`); err != nil {
		return err
	}
	return tx.Commit()
}

// All metadata changes use the same transaction lock. This serializes load
// selection and transfers without depending on a particular controller process.
func (d *Directory) begin(ctx context.Context) (*sql.Tx, error) {
	if d == nil || d.DB == nil {
		return nil, ErrUnavailable
	}
	tx, err := d.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `SELECT set_config('statement_timeout','45s',true),set_config('idle_in_transaction_session_timeout','45s',true)`); err != nil {
		tx.Rollback()
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(1414353747, 1146703442)`); err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func validateNode(n Node) error {
	u, err := url.Parse(n.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return errors.New("cluster: backend endpoint must be an HTTPS origin")
	}
	if strings.TrimSpace(n.ID) == "" || len(n.ID) > 128 || strings.ContainsAny(n.ID, "\r\n\x00") || n.Capacity < 1 || n.Capacity > 1000000 {
		return errors.New("cluster: invalid node identity or capacity")
	}
	if _, err := uuid.Parse(n.Incarnation); err != nil {
		return errors.New("cluster: incarnation must be a UUID")
	}
	return nil
}

// Register rejects reuse of an identity until its old incarnation is fenced.
// A restart on the same VM therefore cannot accidentally inherit old sessions.
func (d *Directory) Register(ctx context.Context, n Node) error {
	if err := validateNode(n); err != nil {
		return err
	}
	initialState := n.State
	if initialState == "" {
		initialState = "ready"
	}
	if initialState != "ready" && initialState != "starting" {
		return fmt.Errorf("invalid initial cluster node state")
	}
	tx, err := d.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var previouslyFenced bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dynamic_cluster_fences WHERE node_id=$1 AND incarnation=$2)`, n.ID, n.Incarnation).Scan(&previouslyFenced); err != nil {
		return err
	}
	if previouslyFenced {
		return ErrStale
	}
	var incarnation, state string
	err = tx.QueryRowContext(ctx, `SELECT incarnation,state FROM dynamic_cluster_nodes WHERE node_id=$1 FOR UPDATE`, n.ID).Scan(&incarnation, &state)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if err == nil && (incarnation != n.Incarnation || state == "fenced") {
		if state != "fenced" {
			return ErrConflict
		}
		if incarnation == n.Incarnation {
			return ErrStale
		}
		// Old assignments are pinned to the fenced incarnation. They remain
		// eligible for transfer; the new process must not inherit them.
		if _, err = tx.ExecContext(ctx, `UPDATE dynamic_cluster_nodes SET incarnation=$2,endpoint=$3,capacity=$4,state=$5,heartbeat=clock_timestamp() WHERE node_id=$1`, n.ID, n.Incarnation, n.URL, n.Capacity, initialState); err != nil {
			return err
		}
	} else if err == sql.ErrNoRows {
		_, err = tx.ExecContext(ctx, `INSERT INTO dynamic_cluster_nodes(node_id,incarnation,endpoint,capacity,state) VALUES($1,$2,$3,$4,$5)`, n.ID, n.Incarnation, n.URL, n.Capacity, initialState)
		if err != nil {
			return err
		}
	} else {
		// Registration retries cannot un-drain a node or alter its endpoint.
		var endpoint string
		var capacity int
		if err = tx.QueryRowContext(ctx, `SELECT endpoint,capacity FROM dynamic_cluster_nodes WHERE node_id=$1`, n.ID).Scan(&endpoint, &capacity); err != nil {
			return err
		}
		if endpoint != n.URL || capacity != n.Capacity {
			return ErrConflict
		}
	}
	return tx.Commit()
}

func (d *Directory) Heartbeat(ctx context.Context, id, incarnation string) error {
	if d == nil || d.DB == nil {
		return ErrUnavailable
	}
	result, err := d.DB.ExecContext(ctx, `UPDATE dynamic_cluster_nodes SET heartbeat=clock_timestamp() WHERE node_id=$1 AND incarnation=$2 AND state IN ('starting','ready','draining')`, id, incarnation)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrStale
	}
	return nil
}

// Activate admits a fully initialized backend; it cannot revive a fenced boot.
func (d *Directory) Activate(ctx context.Context, id, incarnation string) error {
	result, err := d.DB.ExecContext(ctx, `UPDATE dynamic_cluster_nodes SET state='ready' WHERE node_id=$1 AND incarnation=$2 AND state IN ('starting','ready')`, id, incarnation)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrStale
	}
	return nil
}

// Drain stops new assignments but preserves existing ownership and sessions.
func (d *Directory) Drain(ctx context.Context, id, incarnation string) error {
	tx, err := d.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE dynamic_cluster_nodes SET state='draining' WHERE node_id=$1 AND incarnation=$2 AND state IN ('ready','draining')`, id, incarnation)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrStale
	}
	return tx.Commit()
}

// Fence records proof supplied by an infrastructure fencer. Heartbeat timeout
// alone is NEVER proof. Callers must not expose this as a user-facing endpoint.
func (d *Directory) Fence(ctx context.Context, id, incarnation, evidence string) error {
	if strings.TrimSpace(evidence) == "" || len(evidence) > 4096 {
		return errors.New("cluster: fencing evidence required")
	}
	tx, err := d.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE dynamic_cluster_nodes SET state='fenced' WHERE node_id=$1 AND incarnation=$2`, id, incarnation)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrStale
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO dynamic_cluster_fences(fence_id,node_id,incarnation,evidence) VALUES($1,$2,$3,$4)`, uuid.NewString(), id, incarnation, evidence)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (d *Directory) Resolve(ctx context.Context, account string) (Route, error) {
	if strings.HasPrefix(account, meetingPrefix) {
		return Route{}, errors.New("cluster: use authenticated meeting placement for room routes")
	}
	if account == MailIngressAccount || account == AuthIngressAccount {
		return Route{}, errors.New("cluster: ingress is a transport route, not an account assignment")
	}
	if strings.TrimSpace(account) == "" || len(account) > 512 {
		return Route{}, errors.New("cluster: account key required")
	}
	if d == nil || d.DB == nil {
		return Route{}, ErrUnavailable
	}
	// Existing assignments need no controller lock. A slow fence operation
	// must not block unrelated users already served by healthy backends.
	r := Route{Account: account}
	var healthy bool
	err := d.DB.QueryRowContext(ctx, `SELECT a.node_id,a.incarnation,a.generation,n.endpoint,(n.state IN ('ready','draining') AND n.heartbeat > clock_timestamp()-$2::interval AND n.incarnation=a.incarnation) FROM dynamic_cluster_accounts a JOIN dynamic_cluster_nodes n USING(node_id) WHERE a.account_id=$1`, account, d.timeout().String()).Scan(&r.NodeID, &r.Incarnation, &r.Generation, &r.URL, &healthy)
	if err == nil && healthy {
		return r, nil
	}
	if err != nil && err != sql.ErrNoRows {
		return Route{}, err
	}
	tx, err := d.begin(ctx)
	if err != nil {
		return Route{}, err
	}
	defer tx.Rollback()
	r = Route{Account: account}
	var state string
	var live bool
	err = tx.QueryRowContext(ctx, `SELECT a.node_id,a.incarnation,a.generation,n.endpoint,n.state,(n.heartbeat > clock_timestamp()-$2::interval AND n.incarnation=a.incarnation) FROM dynamic_cluster_accounts a JOIN dynamic_cluster_nodes n USING(node_id) WHERE a.account_id=$1`, account, d.timeout().String()).Scan(&r.NodeID, &r.Incarnation, &r.Generation, &r.URL, &state, &live)
	if err != nil && err != sql.ErrNoRows {
		return Route{}, err
	}
	if err == nil && live && state != "fenced" {
		return r, tx.Commit()
	}
	if err == nil {
		var fenced bool
		if e := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dynamic_cluster_fences WHERE node_id=$1 AND incarnation=$2)`, r.NodeID, r.Incarnation).Scan(&fenced); e != nil {
			return Route{}, e
		}
		if !fenced {
			return Route{}, ErrUnavailable
		}
	}
	if r.Generation > 0 {
		var locked string
		if err = tx.QueryRowContext(ctx, `SELECT account_id FROM dynamic_cluster_accounts WHERE account_id=$1 FOR UPDATE SKIP LOCKED`, account).Scan(&locked); err == sql.ErrNoRows {
			return Route{}, ErrUnavailable
		} else if err != nil {
			return Route{}, err
		}
	}
	previous := r.Generation
	// Account count/capacity selects the least loaded eligible backend.
	// Existing accounts never move merely because a new node appeared.
	err = tx.QueryRowContext(ctx, `SELECT n.node_id,n.incarnation,n.endpoint FROM dynamic_cluster_nodes n LEFT JOIN dynamic_cluster_accounts a ON a.node_id=n.node_id AND a.incarnation=n.incarnation WHERE n.state='ready' AND n.heartbeat>clock_timestamp()-$1::interval GROUP BY n.node_id ORDER BY count(a.account_id)::double precision/n.capacity,n.node_id LIMIT 1`, d.timeout().String()).Scan(&r.NodeID, &r.Incarnation, &r.URL)
	if err == sql.ErrNoRows {
		return Route{}, ErrUnavailable
	}
	if err != nil {
		return Route{}, err
	}
	r.Generation = previous + 1
	_, err = tx.ExecContext(ctx, `INSERT INTO dynamic_cluster_accounts(account_id,node_id,incarnation,generation) VALUES($1,$2,$3,$4) ON CONFLICT(account_id) DO UPDATE SET node_id=EXCLUDED.node_id,incarnation=EXCLUDED.incarnation,generation=EXCLUDED.generation`, account, r.NodeID, r.Incarnation, r.Generation)
	if err != nil {
		return Route{}, err
	}
	return r, tx.Commit()
}

// Check is read-only and never acquires an account for a caller. Backend
// adapters invoke it before work and must retain fencing protection in flight.
func (d *Directory) Check(ctx context.Context, r Route) error {
	if strings.HasPrefix(r.Account, meetingPrefix) {
		return ErrStale
	}
	if d == nil || d.DB == nil {
		return ErrUnavailable
	}
	var ok bool
	err := d.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dynamic_cluster_accounts a JOIN dynamic_cluster_nodes n USING(node_id) WHERE a.account_id=$1 AND a.node_id=$2 AND a.incarnation=$3 AND a.generation=$4 AND n.incarnation=a.incarnation AND n.state IN ('ready','draining') AND n.heartbeat>clock_timestamp()-$5::interval)`, r.Account, r.NodeID, r.Incarnation, r.Generation, d.timeout().String()).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return ErrStale
	}
	return nil
}

func (d *Directory) Nodes(ctx context.Context) ([]Node, error) {
	if d == nil || d.DB == nil {
		return nil, ErrUnavailable
	}
	rows, err := d.DB.QueryContext(ctx, `SELECT n.node_id,n.incarnation,n.endpoint,n.capacity,n.state,n.heartbeat,count(a.account_id) FROM dynamic_cluster_nodes n LEFT JOIN dynamic_cluster_accounts a ON a.node_id=n.node_id AND a.incarnation=n.incarnation GROUP BY n.node_id ORDER BY n.node_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	nodes := []Node{}
	for rows.Next() {
		var n Node
		if err := rows.Scan(&n.ID, &n.Incarnation, &n.URL, &n.Capacity, &n.State, &n.Heartbeat, &n.Accounts); err != nil {
			return nil, err
		}
		nodes = append(nodes, n)
	}
	return nodes, rows.Err()
}

func (r Route) String() string {
	return fmt.Sprintf("%s@%s/%s#%d", r.Account, r.NodeID, r.Incarnation, r.Generation)
}
