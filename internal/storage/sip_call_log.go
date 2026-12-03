package storage

import (
	"context"
	"strings"
)

type SIPCallLogRecord struct {
	TenantID, DomainID          string
	Direction, Search, Document string
	StartedMS                   int64
}

type SIPCallLogFilter struct {
	TenantID, DomainID string
	Direction, Query   string
	SinceMS, UntilMS   int64
	Limit, Offset      int
}

func (s *Store) SaveSIPCallLog(ctx context.Context, call SIPCallLogRecord) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO sip_call_log
		(id,tenant_id,domain_id,started_ms,direction,search_text,document)
		VALUES (?,?,NULLIF(?,''),?,?,?,?)`), NewID(), call.TenantID, call.DomainID, call.StartedMS, call.Direction,
		strings.ToLower(call.Search), call.Document)
	return err
}

func (s *Store) ListSIPCallLog(ctx context.Context, f SIPCallLogFilter) ([]string, error) {
	query := `SELECT document FROM sip_call_log WHERE tenant_id=? AND started_ms>=? AND started_ms<?`
	args := []any{f.TenantID, f.SinceMS, f.UntilMS}
	if f.DomainID != "" {
		query += " AND domain_id=?"
		args = append(args, f.DomainID)
	}
	if f.Direction != "" {
		query += " AND direction=?"
		args = append(args, f.Direction)
	}
	if f.Query != "" {
		query += " AND search_text LIKE ? ESCAPE '!'"
		literal := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(strings.ToLower(f.Query))
		args = append(args, "%"+literal+"%")
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(query+" ORDER BY started_ms DESC,id DESC LIMIT ? OFFSET ?"), append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	docs := []string{}
	for rows.Next() {
		var doc string
		if err := rows.Scan(&doc); err != nil {
			return nil, err
		}
		docs = append(docs, doc)
	}
	return docs, rows.Err()
}

func (s *Store) PruneSIPCallLog(ctx context.Context, before int64) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM sip_call_log WHERE started_ms<?`), before)
	return err
}
