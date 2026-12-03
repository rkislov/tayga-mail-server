package cluster

import (
	"context"
	"errors"
)

type Reassignment struct {
	Transferred int   `json:"transferred"`
	Remaining   int64 `json:"remaining"`
}

// ReassignFenced moves only assignments with proof for their exact boot UUID.
// One metadata transaction loads destination weights once, then balances a
// bounded batch. Locked assignments are skipped rather than blocking recovery.
func (d *Directory) ReassignFenced(ctx context.Context, limit int) (Reassignment, error) {
	result := Reassignment{}
	if d == nil || d.DB == nil {
		return result, ErrUnavailable
	}
	if limit < 1 || limit > 1000 {
		return result, errors.New("cluster: reassignment batch must be 1..1000")
	}
	tx, err := d.begin(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT a.account_id,a.node_id,a.incarnation,a.generation FROM dynamic_cluster_accounts a WHERE EXISTS(SELECT 1 FROM dynamic_cluster_fences f WHERE f.node_id=a.node_id AND f.incarnation=a.incarnation) ORDER BY a.account_id LIMIT $1 FOR UPDATE OF a SKIP LOCKED`, limit)
	if err != nil {
		return result, err
	}
	var pending []Route
	for rows.Next() {
		var r Route
		if err = rows.Scan(&r.Account, &r.NodeID, &r.Incarnation, &r.Generation); err != nil {
			rows.Close()
			return result, err
		}
		pending = append(pending, r)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return result, err
	}
	if len(pending) > 0 {
		nodes, err := tx.QueryContext(ctx, `SELECT n.node_id,n.incarnation,n.endpoint,n.capacity,count(a.account_id) FROM dynamic_cluster_nodes n LEFT JOIN dynamic_cluster_accounts a ON a.node_id=n.node_id AND a.incarnation=n.incarnation WHERE n.state='ready' AND n.heartbeat>clock_timestamp()-$1::interval GROUP BY n.node_id ORDER BY n.node_id`, d.timeout().String())
		if err != nil {
			return result, err
		}
		var destinations []Node
		for nodes.Next() {
			var n Node
			if err = nodes.Scan(&n.ID, &n.Incarnation, &n.URL, &n.Capacity, &n.Accounts); err != nil {
				nodes.Close()
				return result, err
			}
			destinations = append(destinations, n)
		}
		err = nodes.Err()
		nodes.Close()
		if err != nil {
			return result, err
		}
		if len(destinations) == 0 {
			if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM dynamic_cluster_accounts a WHERE EXISTS(SELECT 1 FROM dynamic_cluster_fences f WHERE f.node_id=a.node_id AND f.incarnation=a.incarnation)`).Scan(&result.Remaining); err != nil {
				return result, err
			}
			return result, ErrUnavailable
		}
		for _, before := range pending {
			best := 0
			for i := 1; i < len(destinations); i++ {
				if float64(destinations[i].Accounts)/float64(destinations[i].Capacity) < float64(destinations[best].Accounts)/float64(destinations[best].Capacity) {
					best = i
				}
			}
			target := &destinations[best]
			if _, err = tx.ExecContext(ctx, `UPDATE dynamic_cluster_accounts SET node_id=$1,incarnation=$2,generation=generation+1 WHERE account_id=$3`, target.ID, target.Incarnation, before.Account); err != nil {
				return Reassignment{}, err
			}
			target.Accounts++
			result.Transferred++
		}
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM dynamic_cluster_accounts a WHERE EXISTS(SELECT 1 FROM dynamic_cluster_fences f WHERE f.node_id=a.node_id AND f.incarnation=a.incarnation)`).Scan(&result.Remaining); err != nil {
		return Reassignment{}, err
	}
	if err = tx.Commit(); err != nil {
		return Reassignment{}, err
	}
	return result, nil
}
