package storage

import (
	"context"
	"database/sql"
	"errors"
)

var ErrSIPRoutingConflict = errors.New("SIP routing was changed by another administrator")

type SIPRoutingRecord struct {
	TenantID, TenantName string
	DomainID, DomainName string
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
	r, err := db.QueryContext(ctx, `SELECT t.id,t.name,'' AS domain_id,'' AS domain_name,COALESCE(p.revision,0),COALESCE(p.document,'')
		FROM tenants t LEFT JOIN sip_routing p ON p.tenant_id=t.id
		UNION ALL
		SELECT t.id,t.name,d.id,d.name,COALESCE(p.revision,0),COALESCE(p.document,'')
		FROM domains d JOIN tenants t ON t.id=d.tenant_id LEFT JOIN sip_domain_routing p ON p.domain_id=d.id
		ORDER BY 1,3`)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var records []SIPRoutingRecord
	for r.Next() {
		var item SIPRoutingRecord
		if err := r.Scan(&item.TenantID, &item.TenantName, &item.DomainID, &item.DomainName, &item.Revision, &item.Document); err != nil {
			return nil, err
		}
		records = append(records, item)
	}
	return records, r.Err()
}

// Serializing saves also protects inbound uniqueness across organizations that share a SIP peer.
func (s *Store) ChangeSIPRouting(ctx context.Context, tenantID, domainID string, revision int64, prepare func([]SIPRoutingRecord) (string, error)) ([]SIPRoutingRecord, error) {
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
		if item.TenantID != tenantID || item.DomainID != domainID {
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
		if domainID == "" {
			_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO sip_routing(tenant_id,revision,document) VALUES(?,?,?)
				ON CONFLICT(tenant_id) DO UPDATE SET revision=excluded.revision,document=excluded.document`), tenantID, next, doc)
		} else {
			_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO sip_domain_routing(domain_id,revision,document) VALUES(?,?,?)
				ON CONFLICT(domain_id) DO UPDATE SET revision=excluded.revision,document=excluded.document`), domainID, next, doc)
		}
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
