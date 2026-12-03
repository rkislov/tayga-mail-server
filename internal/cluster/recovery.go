package cluster

import (
	"context"
	"errors"
	"time"
)

// RecoveryWorker redistributes assignments whose exact boot has verified fence
// proof. An optional infrastructure fencer also enables automatic power-off of
// expired peers. A heartbeat timeout alone never permits account transfer.
type RecoveryWorker struct {
	Directory *Directory
	Self      string
	Fencer    Fencer
	Interval  time.Duration
	OnError   func(string, error)
}

func (w *RecoveryWorker) Run(ctx context.Context) error {
	if w.Directory == nil {
		return errors.New("cluster: directory required")
	}
	interval := w.Interval
	if interval <= 0 {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		scanCtx, cancelScan := context.WithTimeout(ctx, 5*time.Second)
		nodes, err := w.Directory.Nodes(scanCtx)
		cancelScan()
		if err != nil && w.OnError != nil && ctx.Err() == nil {
			w.OnError("", err)
		}
		for _, node := range nodes {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if w.Fencer == nil || node.ID == w.Self || node.State == "fenced" {
				continue
			}
			attemptCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
			err := w.Directory.Recover(attemptCtx, node.ID, node.Incarnation, w.Fencer)
			cancel()
			if err != nil && !errors.Is(err, ErrConflict) && !errors.Is(err, ErrStale) && w.OnError != nil && ctx.Err() == nil {
				w.OnError(node.ID, err)
			}
		}
		// Reassignment also runs without a helper: an operator may already
		// have recorded verified infrastructure fencing through the CLI.
		batchCtx, stop := context.WithTimeout(ctx, 5*time.Second)
		report, reassignErr := w.Directory.ReassignFenced(batchCtx, 256)
		stop()
		if reassignErr != nil && ctx.Err() == nil && w.OnError != nil {
			w.OnError("", reassignErr)
		}
		if reassignErr == nil && report.Transferred > 0 && report.Remaining > 0 {
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
