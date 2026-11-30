package storage

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
)

type SpaceProduct struct {
	TenantID string `json:"tenant_id,omitempty"`
	DomainID string `json:"domain_id,omitempty"`
	SpaceID  string `json:"space_id"`
	Kind     string `json:"kind"`
	ItemID   string `json:"item_id"`
	BoardID  string `json:"board_id,omitempty"`
}

var productIDPattern = regexp.MustCompile(`^[a-z0-9]{26,27}$`)

func (p SpaceProduct) Valid() bool {
	return (p.Kind == "boards" || p.Kind == "playbooks") && productIDPattern.MatchString(p.ItemID) &&
		(p.BoardID == "" || p.Kind == "playbooks" && productIDPattern.MatchString(p.BoardID))
}

type spaceProductQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (s *Store) listSpaceProducts(ctx context.Context, q spaceProductQueryer, space, tenant, domain string) ([]SpaceProduct, error) {
	query := `SELECT tenant_id,domain_id,space_id,kind,item_id,COALESCE(board_id,'')
   FROM space_products WHERE space_id=?`
	args := []any{space}
	if domain != "" {
		query += " AND tenant_id=? AND domain_id=?"
		args = append(args, tenant, domain)
	}
	rows, err := q.QueryContext(ctx, s.rebind(query+" ORDER BY kind,item_id"), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SpaceProduct{}
	for rows.Next() {
		var p SpaceProduct
		if err = rows.Scan(&p.TenantID, &p.DomainID, &p.SpaceID, &p.Kind, &p.ItemID, &p.BoardID); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
func (s *Store) ListSpaceProducts(ctx context.Context, space, tenant, domain string) ([]SpaceProduct, error) {
	return s.listSpaceProducts(ctx, s.db, space, tenant, domain)
}
func (s *Store) SetSpaceProduct(ctx context.Context, actor string, p SpaceProduct) error {
	if !p.Valid() || (p.SpaceID != "" && !ValidFileSpaceID(p.SpaceID)) {
		return ErrFileSpaceInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var old string
	var actorTenant, actorDomain string
	if err = tx.QueryRowContext(ctx, s.rebind("SELECT tenant_id,domain_id FROM users WHERE id=? AND enabled"), actor).Scan(&actorTenant, &actorDomain); err != nil {
		return mapErr(err)
	}
	if actorTenant != p.TenantID || actorDomain != p.DomainID {
		return ErrFileSpaceForbidden
	}
	err = tx.QueryRowContext(ctx, s.rebind("SELECT space_id FROM space_products WHERE tenant_id=? AND domain_id=? AND kind=? AND item_id=?"), p.TenantID, p.DomainID, p.Kind, p.ItemID).Scan(&old)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	for _, space := range []string{old, p.SpaceID} {
		if space == "" {
			continue
		}
		var tenant string
		if err = tx.QueryRowContext(ctx, s.rebind("SELECT tenant_id FROM file_spaces WHERE id=?"), space).Scan(&tenant); err != nil {
			return mapErr(err)
		}
		rights, err := s.fileSpaceRights(ctx, tx, space, actor)
		if err != nil {
			return err
		}
		if tenant != p.TenantID || (rights != "manage" && rights != "write") {
			return ErrFileSpaceForbidden
		}
	}
	if old != "" && old != p.SpaceID && p.Kind == "boards" {
		var dependents int
		if err = tx.QueryRowContext(ctx, s.rebind("SELECT COUNT(*) FROM space_products WHERE tenant_id=? AND domain_id=? AND space_id=? AND board_id=?"), p.TenantID, p.DomainID, old, p.ItemID).Scan(&dependents); err != nil {
			return err
		}
		if dependents != 0 {
			return ErrFileSpaceConflict
		}
	}
	if p.SpaceID == "" && old == "" {
		return nil
	}
	var result sql.Result
	if p.SpaceID == "" {
		result, err = tx.ExecContext(ctx, s.rebind("DELETE FROM space_products WHERE tenant_id=? AND domain_id=? AND kind=? AND item_id=? AND space_id=?"), p.TenantID, p.DomainID, p.Kind, p.ItemID, old)
	} else {
		if p.BoardID != "" {
			var count int
			err = tx.QueryRowContext(ctx, s.rebind("SELECT COUNT(*) FROM space_products WHERE tenant_id=? AND domain_id=? AND space_id=? AND kind='boards' AND item_id=?"), p.TenantID, p.DomainID, p.SpaceID, p.BoardID).Scan(&count)
			if err != nil {
				return err
			}
			if count != 1 {
				return ErrFileSpaceInvalid
			}
		}
		result, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO space_products(tenant_id,domain_id,space_id,kind,item_id,board_id)
   VALUES(?,?,?,?,?,NULLIF(?,''))
   ON CONFLICT (tenant_id,domain_id,kind,item_id)
   DO UPDATE SET space_id=excluded.space_id,board_id=excluded.board_id WHERE space_products.space_id=?`),
			p.TenantID, p.DomainID, p.SpaceID, p.Kind, p.ItemID, p.BoardID, old)
	}
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return ErrFileSpaceConflict
	}
	return tx.Commit()
}

// An upstream product deletion keeps scenarios linked to the workspace.
func (s *Store) RemoveDeletedSpaceProduct(ctx context.Context, p SpaceProduct) error {
	if !p.Valid() {
		return ErrFileSpaceInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if p.Kind == "boards" {
		if _, err = tx.ExecContext(ctx, s.rebind(`UPDATE space_products SET board_id=NULL
			WHERE tenant_id=? AND domain_id=? AND kind='playbooks' AND board_id=?`), p.TenantID, p.DomainID, p.ItemID); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, s.rebind(`DELETE FROM space_products
		WHERE tenant_id=? AND domain_id=? AND kind=? AND item_id=?`), p.TenantID, p.DomainID, p.Kind, p.ItemID); err != nil {
		return err
	}
	return tx.Commit()
}
