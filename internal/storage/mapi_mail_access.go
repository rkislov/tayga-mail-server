// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

type mapiMailActorKey struct{}
type mapiMailActor struct{ actor, sourceOwner, destinationOwner string }

// WithMAPIMailActor retains the logged-in user across native mailbox writes
// that otherwise operate as the owner. Never carry cached grants into the tx.
func WithMAPIMailActor(ctx context.Context, actor, sourceOwner, destinationOwner string) context.Context {
	return context.WithValue(ctx, mapiMailActorKey{}, mapiMailActor{actor, sourceOwner, destinationOwner})
}

// The transaction, not the caller, specifies the rights needed for this
// operation. Lock both mailboxes in a consistent order for transfers.
func (s *Store) checkMAPIMailAccessTx(ctx context.Context, tx *sql.Tx, source, destination, need string) error {
	a, ok := ctx.Value(mapiMailActorKey{}).(mapiMailActor)
	if !ok {
		return nil
	}
	if a.actor == "" || source == "" || a.sourceOwner == "" || (destination == "") != (a.destinationOwner == "") {
		return ErrUnauthorized
	}
	src, srcNeed, srcOwner := source, need, a.sourceOwner
	dst, dstNeed, dstOwner := destination, "i", a.destinationOwner
	if dst != "" && dst < src {
		src, dst = dst, src
		srcNeed, dstNeed = dstNeed, srcNeed
		srcOwner, dstOwner = dstOwner, srcOwner
	}
	if err := s.mapiMailRightTx(ctx, tx, a.actor, srcOwner, src, srcNeed); err != nil {
		return err
	}
	if dst != "" {
		return s.mapiMailRightTx(ctx, tx, a.actor, dstOwner, dst, dstNeed)
	}
	return nil
}

// Lock the actual grant until commit so that deleting or downgrading an
// ACL/delegate row cannot race the message write. SQLite serializes writers.
func (s *Store) mapiMailRightTx(ctx context.Context, tx *sql.Tx, actor, owner, mailbox, need string) error {
	q := `SELECT b.name FROM mailboxes b
 JOIN users o ON o.id=b.user_id JOIN users a ON a.tenant_id=o.tenant_id
 WHERE b.id=? AND b.user_id=? AND a.id=? AND a.enabled=TRUE AND o.enabled=TRUE
 AND a.auth_source<>'resource' AND o.auth_source<>'resource'`
	lock := ""
	if s.dialect == DialectPostgres {
		q += " FOR UPDATE OF b FOR SHARE OF a,o"
		lock = " FOR SHARE"
	} else if _, err := tx.ExecContext(ctx, s.rebind("UPDATE mailboxes SET uidnext=uidnext WHERE id=?"), mailbox); err != nil {
		return err
	}
	var name string
	err := tx.QueryRowContext(ctx, s.rebind(q), mailbox, owner, actor).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUnauthorized
	}
	if err != nil {
		return err
	}
	if actor == owner {
		return nil
	}
	var d MailboxDelegate
	err = tx.QueryRowContext(ctx, s.rebind(`SELECT can_read,can_manage_mail,ews_inbox_permission
 FROM mailbox_delegates WHERE owner_id=? AND delegate_id=?`+lock), owner, actor).Scan(&d.CanRead, &d.CanManageMail, &d.EWSInboxPermission)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	rights := delegateMailboxRights(&d, name)
	if rights == "" {
		err = tx.QueryRowContext(ctx, s.rebind("SELECT rights FROM mailbox_acl WHERE mailbox_id=? AND grantee_user_id=?"+lock), mailbox, actor).Scan(&rights)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUnauthorized
		}
		if err != nil {
			return err
		}
	}
	for _, r := range "lr" + need {
		if !strings.ContainsRune(rights, r) {
			return ErrUnauthorized
		}
	}
	return nil
}
