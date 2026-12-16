package storage

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// CommitReliabilityAlert persists a transition, the administrators' journal
// entries and their push jobs as a unit. Only the winning worker notifies
// connected clients. An empty fingerprint means the condition has cleared.
func (s *Store) CommitReliabilityAlert(ctx context.Context, scope, fingerprint string, admins []string, event UserNotification, push string) ([]string, error) {
	if scope == "" || !strings.HasPrefix(event.EventID, "health-") || event.CreatedAt.IsZero() || len(event.Payload) > 65536 {
		return nil, errors.New("invalid reliability event")
	}
	var previous string
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT fingerprint FROM reliability_alerts WHERE scope=?`), scope).Scan(&previous)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if previous == fingerprint {
		return nil, nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Compare against the value observed above so two leaders reading a
	// shared journal cannot emit the same transition or overwrite a newer one.
	res, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO reliability_alerts(scope,fingerprint,changed_ns)
		VALUES(?,?,?) ON CONFLICT(scope) DO UPDATE SET fingerprint=excluded.fingerprint, changed_ns=excluded.changed_ns
		WHERE reliability_alerts.fingerprint=? AND reliability_alerts.changed_ns < excluded.changed_ns`),
		scope, fingerprint, event.CreatedAt.UnixNano(), previous)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return nil, err
	}
	recipients, err := s.enabledGlobalAdmins(ctx, tx, admins)
	if err != nil {
		return nil, err
	}
	if len(recipients) == 0 && fingerprint != "" {
		// Do not acknowledge an alert before the first administrator exists.
		return nil, errors.New("no enabled global administrator for reliability alert")
	}
	for _, user := range recipients {
		added, err := s.appendNotification(ctx, tx, user, &event, push)
		if err != nil {
			return nil, err
		}
		if !added {
			return nil, errors.New("duplicate reliability event ID")
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return recipients, nil
}

func (s *Store) enabledGlobalAdmins(ctx context.Context, tx *sql.Tx, admins []string) ([]string, error) {
	allowed := make(map[string]bool, len(admins))
	for _, email := range admins {
		if a := strings.ToLower(strings.TrimSpace(email)); a != "" {
			allowed[a] = true
		}
	}
	var args []any
	query := `SELECT id,email,roles FROM users WHERE enabled=TRUE AND (LOWER(roles) LIKE '%admin%'`
	if len(allowed) > 0 {
		query += " OR LOWER(email) IN (" + placeholders(len(allowed)) + ")"
		for email := range allowed {
			args = append(args, email)
		}
	}
	// Match the API's exact global role check. Order journal writes by user
	// ID to avoid lock inversions when distinct conditions fire concurrently.
	rows, err := tx.QueryContext(ctx, s.rebind(query+") ORDER BY id"), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, email, roles string
		if err := rows.Scan(&id, &email, &roles); err != nil {
			return nil, err
		}
		if IsGlobalAdmin(roles) || allowed[strings.ToLower(email)] {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}
