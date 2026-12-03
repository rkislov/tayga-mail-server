package storage

import (
	"context"
	"database/sql"
	"errors"
)

var ErrSIPForwardLoop = errors.New("SIP forwarding forms a loop or exceeds the hop limit")

const MaxSIPForwardHops = 16

type SIPForwardCondition uint8

const (
	SIPForwardAlways SIPForwardCondition = iota + 1
	SIPForwardBusy
	SIPForwardNoAnswer
)

func (e *SIPExtension) ForwardTarget(condition SIPForwardCondition) string {
	switch condition {
	case SIPForwardAlways:
		return e.ForwardUserID
	case SIPForwardBusy:
		return e.ForwardBusyUserID
	case SIPForwardNoAnswer:
		return e.ForwardNoAnswerUserID
	default:
		return ""
	}
}

func (s *Store) SetSIPCallForward(ctx context.Context, line *SIPExtension, condition SIPForwardCondition, destination string) error {
	var column string
	switch condition {
	case SIPForwardAlways:
		column = "forward_user_id"
	case SIPForwardBusy:
		column = "forward_busy_user_id"
	case SIPForwardNoAnswer:
		column = "forward_no_answer_user_id"
	default:
		return errors.New("invalid SIP forwarding condition")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Serialize changes so two lines cannot forward to each other concurrently.
	if _, err := tx.ExecContext(ctx, `UPDATE sip_routing_lock SET generation=generation WHERE id=1`); err != nil {
		return err
	}
	if err := s.checkSIPForwarding(ctx, tx, line, destination); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO sip_call_preferences(user_id,`+column+`)
		SELECT user_id,NULLIF(?,'') FROM sip_extensions WHERE user_id=? AND tenant_id=? AND credential_id=?
		ON CONFLICT(user_id) DO UPDATE SET `+column+`=excluded.`+column),
		destination, line.UserID, line.TenantID, line.CredentialID)
	if err := sipPreferencesResult(result, err); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) checkSIPForwarding(ctx context.Context, tx *sql.Tx, line *SIPExtension, destination string) error {
	depths := make(map[string]int)
	var visit func(string, int) error
	visit = func(target string, depth int) error {
		if target == "" {
			return nil
		}
		if target == line.UserID || depth > MaxSIPForwardHops {
			return ErrSIPForwardLoop
		}
		if depths[target] >= depth {
			return nil
		}
		depths[target] = depth
		var links [3]string
		err := tx.QueryRowContext(ctx, s.rebind(`SELECT COALESCE(p.forward_user_id,''),COALESCE(p.forward_busy_user_id,''),COALESCE(p.forward_no_answer_user_id,'')
			FROM sip_extensions e LEFT JOIN sip_call_preferences p ON p.user_id=e.user_id
			WHERE e.user_id=? AND e.tenant_id=?`), target, line.TenantID).Scan(&links[0], &links[1], &links[2])
		if err != nil {
			return mapErr(err)
		}
		for _, next := range links {
			if err := visit(next, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	return visit(destination, 1)
}

func (s *Store) SetSIPDoNotDisturb(ctx context.Context, line *SIPExtension, active bool) error {
	result, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO sip_call_preferences(user_id,do_not_disturb)
		SELECT user_id,? FROM sip_extensions WHERE user_id=? AND tenant_id=? AND credential_id=?
		ON CONFLICT(user_id) DO UPDATE SET do_not_disturb=excluded.do_not_disturb`),
		active, line.UserID, line.TenantID, line.CredentialID)
	return sipPreferencesResult(result, err)
}

func (s *Store) SetSIPCallWaiting(ctx context.Context, line *SIPExtension, active bool) error {
	result, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO sip_call_preferences(user_id,call_waiting)
		SELECT user_id,? FROM sip_extensions WHERE user_id=? AND tenant_id=? AND credential_id=?
		ON CONFLICT(user_id) DO UPDATE SET call_waiting=excluded.call_waiting`),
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
