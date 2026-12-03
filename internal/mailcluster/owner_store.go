package mailcluster

import (
	"context"

	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/mailstore"
)

// ForOwner binds a background attempt to this exact owner and route generation.
// It never delegates to a successor while a delivery receipt transaction holds
// the job lock. Check performs read-only validation, not directory assignment.
func (b *Backend) ForOwner(ctx context.Context, userID string) (*mailstore.Store, error) {
	user, err := b.Store.GetUserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !user.Enabled {
		return nil, cluster.ErrNotOwner
	}
	route, err := b.Directory.Resolve(ctx, Account(userID))
	if err != nil {
		return nil, err
	}
	if route.NodeID != b.Node.ID || route.Incarnation != b.Node.Incarnation {
		return nil, cluster.ErrNotOwner
	}
	if err = b.Directory.Check(ctx, route); err != nil {
		return nil, err
	}
	local := b.Mailstore.Local()
	return local.WithRouter(&ownerRouter{backend: b, ctx: ctx, route: route, email: user.Email, local: local}), nil
}

type ownerRouter struct {
	backend *Backend
	ctx     context.Context
	route   cluster.Route
	email   string
	local   *mailstore.Store
}

func (r *ownerRouter) Route(op mailstore.Operation) (mailstore.Result, bool, error) {
	empty := mailstore.Result{}
	if err := r.ctx.Err(); err != nil {
		return empty, true, err
	}
	if err := r.backend.Directory.Check(r.ctx, r.route); err != nil {
		return empty, true, err
	}
	if r.backend.Before != nil {
		if err := r.backend.Before(); err != nil {
			return empty, true, err
		}
	}
	if err := r.ctx.Err(); err != nil {
		return empty, true, err
	}
	if err := r.local.ValidateScope(op, r.email); err != nil {
		return empty, true, err
	}
	if err := r.ctx.Err(); err != nil {
		return empty, true, err
	}
	result, err := r.local.Execute(op)
	return result, true, err
}
