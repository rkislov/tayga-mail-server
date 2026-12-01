package cluster

import (
	"context"
	"errors"
	"time"
)

// Agent belongs to a single backend process. Stop must cancel all listeners,
// sessions AND background writers; it must not merely change /readyz.
type Agent struct {
	Directory *Directory
	Node      Node
	Interval  time.Duration
	Stop      func(error)
	Before    func(context.Context) error // storage health before advertising liveness
}

// Run fails closed on the first unsuccessful heartbeat. It intentionally does
// not retry with a new incarnation or automatically release assignments.
// External fencing is still required before another process writes to NFS.
func (a *Agent) Run(ctx context.Context) error {
	if a.Directory == nil || a.Stop == nil {
		return errors.New("cluster: directory and fail-closed stop callback required")
	}
	interval := a.Interval
	if interval <= 0 {
		interval = a.Directory.timeout() / 3
	}
	if interval <= 0 || interval >= a.Directory.timeout()/2 {
		return errors.New("cluster: heartbeat interval must be less than half the node timeout")
	}
	if a.Before != nil {
		if err := a.Before(ctx); err != nil {
			a.Stop(err)
			return err
		}
	}
	if err := a.Directory.Register(ctx, a.Node); err != nil {
		return err
	}
	timer := time.NewTicker(interval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			checkCtx, cancel := context.WithTimeout(ctx, interval)
			var err error
			if a.Before != nil {
				err = a.Before(checkCtx)
			}
			if err == nil {
				err = a.Directory.Heartbeat(checkCtx, a.Node.ID, a.Node.Incarnation)
			}
			cancel()
			if err != nil {
				a.Stop(err)
				return err
			}
		}
	}
}

// WriterGate adapts an already resolved route to the existing ha.WriterGate
// contract. It does not acquire or transfer ownership while writing.
type WriterGate struct {
	Directory *Directory
	Node      Node
	Resolve   func(context.Context, string) (Route, error)
}

func (w WriterGate) AllowWrite(ctx context.Context, account string) error {
	if w.Directory == nil || w.Resolve == nil {
		return ErrUnavailable
	}
	r, err := w.Resolve(ctx, account)
	if err != nil {
		return err
	}
	if r.NodeID != w.Node.ID || r.Incarnation != w.Node.Incarnation {
		return ErrNotOwner
	}
	return w.Directory.Check(ctx, r)
}
