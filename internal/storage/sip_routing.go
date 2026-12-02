package storage

import (
	"context"
	"database/sql"
	"errors"
)

var ErrSIPRoutingConflict = errors.New("SIP routing was changed by another administrator")

type SIPRoutingRecord struct {
	TenantID, TenantName string
	Revision             int64
	Document             string
}

type sipRoutingReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (s *Store) ListSIPRouting(ctx context.Context) ([]SIPRoutingRecord, error) {
	return readSIPRouting(ctx, s.db)
}

func readSIPRouting(ctx context.Context, db sipRoutingReader) ([]SIPRoutingRecord, error) {
	r, err := db.QueryContext(ctx, `SELECT t.id,t.name,COALESCE(p.revision,0),COALESCE(p.document,'') FROM tenants t
		LEFT JOIN sip_routing p ON p.tenant_id=t.id ORDER BY t.id`)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var records []SIPRoutingRecord
	for r.Next() {
		var item SIPRoutingRecord
		if err := r.Scan(&item.TenantID, &item.TenantName, &item.Revision, &item.Document); err != nil {
			return nil, err
		}
		records = append(records, item)
	}
	return records, r.Err()
}

// Serializing saves also protects inbound uniqueness across organizations that share a SIP peer.
func (s *Store) ChangeSIPRouting(ctx context.Context, tenantID string, revision int64, prepare func([]SIPRoutingRecord) (string, error)) ([]SIPRoutingRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE sip_routing_lock SET generation=generation+1 WHERE id=1`); err != nil {
		return nil, err
	}
	items, err := readSIPRouting(ctx, tx)
	if err != nil {
		return nil, err
	}
	for i, item := range items {
		if item.TenantID != tenantID {
			continue
		}
		if item.Revision != revision {
			return nil, ErrSIPRoutingConflict
		}
		doc, err := prepare(items)
		if err != nil {
			return nil, err
		}
		next := revision + 1
		_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO sip_routing(tenant_id,revision,document) VALUES(?,?,?)
			ON CONFLICT(tenant_id) DO UPDATE SET revision=excluded.revision,document=excluded.document`), tenantID, next, doc)
		if err != nil {
			return nil, err
		}
		items[i].Document, items[i].Revision = doc, next
		if err = tx.Commit(); err != nil {
			return nil, err
		}
		return items, nil
	}
	return nil, ErrNotFound
}
