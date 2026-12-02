package storage

import (
	"context"
	"database/sql"
	"errors"
)

var ErrSIPForwardLoop = errors.New("SIP forwarding forms a loop or exceeds the hop limit")

const MaxSIPForwardHops = 16

func (s *Store) SetSIPCallForward(ctx context.Context, line *SIPExtension, destination string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Serialize changes so two lines cannot forward to each other concurrently.
	if _, err := tx.ExecContext(ctx, `UPDATE sip_routing_lock SET generation=generation WHERE id=1`); err != nil {
		return err
	}
	visited := map[string]bool{line.UserID: true}
	for target := destination; target != ""; {
		if visited[target] || len(visited) > MaxSIPForwardHops {
			return ErrSIPForwardLoop
		}
		visited[target] = true
		err := tx.QueryRowContext(ctx, s.rebind(`SELECT COALESCE(p.forward_user_id,'')
			FROM sip_extensions e LEFT JOIN sip_call_preferences p ON p.user_id=e.user_id
			WHERE e.user_id=? AND e.tenant_id=?`), target, line.TenantID).Scan(&target)
		if err != nil {
			return mapErr(err)
		}
	}
	result, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO sip_call_preferences(user_id,forward_user_id)
		SELECT user_id,NULLIF(?,'') FROM sip_extensions WHERE user_id=? AND tenant_id=? AND credential_id=?
		ON CONFLICT(user_id) DO UPDATE SET forward_user_id=excluded.forward_user_id`),
		destination, line.UserID, line.TenantID, line.CredentialID)
	if err := sipPreferencesResult(result, err); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SetSIPDoNotDisturb(ctx context.Context, line *SIPExtension, active bool) error {
	result, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO sip_call_preferences(user_id,do_not_disturb)
		SELECT user_id,? FROM sip_extensions WHERE user_id=? AND tenant_id=? AND credential_id=?
		ON CONFLICT(user_id) DO UPDATE SET do_not_disturb=excluded.do_not_disturb`),
		active, line.UserID, line.TenantID, line.CredentialID)
	return sipPreferencesResult(result, err)
}

func sipPreferencesResult(result sql.Result, err error) error {
	if err != nil {
		return mapErr(err)
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count == 0 {
		return ErrNotFound
	}
	return nil
}
