package cluster

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
)

var ErrNoStandby = errors.New("cluster: no live ready replacement backend")

// Resume reverses drain only for the exact live, unfenced boot. It cannot
// revive a stopped/fenced VM or replace registration of a new incarnation.
func (d *Directory) Resume(ctx context.Context, id, incarnation string) error {
	tx, err := d.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE dynamic_cluster_nodes n SET state='ready' WHERE node_id=$1 AND incarnation=$2 AND state IN ('ready','draining') AND heartbeat>clock_timestamp()-$3::interval AND NOT EXISTS(SELECT 1 FROM dynamic_cluster_fences f WHERE f.node_id=n.node_id AND f.incarnation=n.incarnation)`, id, incarnation, d.timeout().String())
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
	return tx.Commit()
}

func readyReplacement(ctx context.Context, tx *sql.Tx, id, timeout string) error {
	var ready bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dynamic_cluster_nodes WHERE node_id<>$1 AND state='ready' AND heartbeat>clock_timestamp()-$2::interval)`, id, timeout).Scan(&ready); err != nil {
		return err
	}
	if !ready {
		return ErrNoStandby
	}
	return nil
}

// Retire is the explicit planned-maintenance operation: commit drain first,
// then power-isolate this exact VM boot even while its heartbeat is live.
// Failure leaves the node draining; Resume requires it to still be healthy.
func (d *Directory) Retire(ctx context.Context, id, incarnation string, fencer Fencer) error {
	if fencer == nil {
		return errors.New("cluster: infrastructure fencer required for retirement")
	}
	tx, err := d.begin(ctx)
	if err != nil {
		return err
	}
	var current, state string
	err = tx.QueryRowContext(ctx, `SELECT incarnation,state FROM dynamic_cluster_nodes WHERE node_id=$1 FOR UPDATE`, id).Scan(&current, &state)
	if err != nil {
		tx.Rollback()
		return err
	}
	if current != incarnation {
		tx.Rollback()
		return ErrStale
	}
	if state == "fenced" {
		tx.Rollback()
		return nil
	}
	if state != "ready" && state != "draining" {
		tx.Rollback()
		return ErrConflict
	}
	if err = readyReplacement(ctx, tx, id, d.timeout().String()); err != nil {
		tx.Rollback()
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE dynamic_cluster_nodes SET state='draining' WHERE node_id=$1 AND incarnation=$2`, id, incarnation); err != nil {
		tx.Rollback()
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	tx, err = d.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n Node
	if err = tx.QueryRowContext(ctx, `SELECT node_id,incarnation,endpoint,capacity,state,heartbeat FROM dynamic_cluster_nodes WHERE node_id=$1 FOR UPDATE`, id).Scan(&n.ID, &n.Incarnation, &n.URL, &n.Capacity, &n.State, &n.Heartbeat); err != nil {
		return err
	}
	if n.Incarnation != incarnation {
		return ErrStale
	}
	if n.State == "fenced" {
		return tx.Commit()
	}
	if n.State != "draining" {
		return ErrConflict
	}
	if err = readyReplacement(ctx, tx, id, d.timeout().String()); err != nil {
		return err
	}
	request := FenceRequest{Attempt: uuid.NewString(), Node: n}
	proof, err := fencer.Fence(ctx, request)
	if err != nil {
		return err
	}
	if err = verifyProof(request, proof); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE dynamic_cluster_nodes SET state='fenced' WHERE node_id=$1 AND incarnation=$2`, id, incarnation); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO dynamic_cluster_fences(fence_id,node_id,incarnation,evidence) VALUES($1,$2,$3,$4)`, request.Attempt, id, incarnation, proof.Evidence); err != nil {
		return err
	}
	return tx.Commit()
}
