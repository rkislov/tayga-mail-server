package cluster

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

type NodeInspection struct {
	Node
	Alive               bool    `json:"alive"`
	AcceptsNew          bool    `json:"accepts_new"`
	HeartbeatAgeSeconds float64 `json:"heartbeat_age_seconds"`
}
type AssignmentInspection struct {
	Route
	State string `json:"state"`
}
type Inspection struct {
	ObservedAt           time.Time             `json:"observed_at"`
	TimeoutSeconds       float64               `json:"timeout_seconds"`
	Nodes                []NodeInspection      `json:"nodes"`
	TotalAssignments     int64                 `json:"total_assignments"`
	AvailableAssignments int64                 `json:"available_assignments"`
	AwaitingFencing      int64                 `json:"awaiting_fencing"`
	AwaitingReassignment int64                 `json:"awaiting_reassignment"`
	Assignment           *AssignmentInspection `json:"assignment,omitempty"`
}

// Inspect is a consistent, read-only snapshot. In contrast to Resolve it never
// creates an assignment, moves ownership or invokes an infrastructure fencer.
func (d *Directory) Inspect(ctx context.Context, account string) (Inspection, error) {
	out := Inspection{Nodes: []NodeInspection{}}
	if d == nil || d.DB == nil {
		return out, ErrUnavailable
	}
	out.TimeoutSeconds = d.timeout().Seconds()
	if len(account) > 512 || account != "" && strings.TrimSpace(account) == "" {
		return out, errors.New("cluster: invalid account key")
	}
	tx, err := d.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT set_config('statement_timeout','45s',true),set_config('idle_in_transaction_session_timeout','45s',true)`); err != nil {
		return out, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&out.ObservedAt); err != nil {
		return out, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT n.node_id,n.incarnation,n.endpoint,n.capacity,n.state,n.heartbeat,count(a.account_id) FROM dynamic_cluster_nodes n LEFT JOIN dynamic_cluster_accounts a ON a.node_id=n.node_id AND a.incarnation=n.incarnation GROUP BY n.node_id ORDER BY n.node_id`)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var n NodeInspection
		if err = rows.Scan(&n.ID, &n.Incarnation, &n.URL, &n.Capacity, &n.State, &n.Heartbeat, &n.Accounts); err != nil {
			rows.Close()
			return out, err
		}
		n.HeartbeatAgeSeconds = out.ObservedAt.Sub(n.Heartbeat).Seconds()
		if n.HeartbeatAgeSeconds < 0 {
			n.HeartbeatAgeSeconds = 0
		}
		n.Alive = n.State != "fenced" && n.Heartbeat.After(out.ObservedAt.Add(-d.timeout()))
		n.AcceptsNew = n.Alive && n.State == "ready"
		out.Nodes = append(out.Nodes, n)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	q := `SELECT a.account_id,a.node_id,a.incarnation,a.generation,n.endpoint,(n.incarnation=a.incarnation AND n.state IN ('ready','draining') AND n.heartbeat>$1),EXISTS(SELECT 1 FROM dynamic_cluster_fences f WHERE f.node_id=a.node_id AND f.incarnation=a.incarnation) FROM dynamic_cluster_accounts a JOIN dynamic_cluster_nodes n USING(node_id)`
	rows, err = tx.QueryContext(ctx, q, out.ObservedAt.Add(-d.timeout()))
	if err != nil {
		return out, err
	}
	if account != "" {
		out.Assignment = &AssignmentInspection{Route: Route{Account: account}, State: "unassigned"}
	}
	for rows.Next() {
		var r Route
		var available, fenced bool
		if err = rows.Scan(&r.Account, &r.NodeID, &r.Incarnation, &r.Generation, &r.URL, &available, &fenced); err != nil {
			rows.Close()
			return out, err
		}
		state := "awaiting_fencing"
		out.TotalAssignments++
		if available {
			state = "available"
			out.AvailableAssignments++
		} else if fenced {
			state = "awaiting_reassignment"
			out.AwaitingReassignment++
		} else {
			out.AwaitingFencing++
		}
		if account == r.Account {
			out.Assignment = &AssignmentInspection{Route: r, State: state}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	if account == MailIngressAccount || account == AuthIngressAccount {
		out.Assignment = &AssignmentInspection{Route: Route{Account: account}, State: "transport"}
	}
	return out, tx.Commit()
}
