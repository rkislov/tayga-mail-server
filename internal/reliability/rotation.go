package reliability

import (
	"context"
	"time"

	"github.com/tayga/tms/internal/backup/rotation"
)

// Hashing a large archive must not stall monitoring. Only one run can be
// active per process. The registry also locks against manual CLI runs.
func (m *Monitor) rotateLoop(ctx context.Context) {
	var next time.Time
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for ctx.Err() == nil {
		if m.leader.IsLeader() && !time.Now().Before(next) {
			m.rotate(ctx)
			next = time.Now().Add(24 * time.Hour)
			if m.rotationStatus().State != "ok" {
				next = time.Now().Add(time.Hour)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (m *Monitor) rotationStatus() Rotation {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.status.Rotation
}

func (m *Monitor) rotate(ctx context.Context) {
	if !m.cfg.RotateBackups || !m.leader.IsLeader() {
		return
	}
	m.mu.Lock()
	m.status.Rotation.State = "running"
	m.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if !m.leader.IsLeader() {
					cancel()
					return
				}
			}
		}
	}()
	report, err := rotation.Run(ctx, m.cfg.BackupDir, rotation.Policy{KeepLast: m.cfg.KeepLast, KeepDays: m.cfg.KeepDays}, true)
	cancel()
	<-done
	now := time.Now().UTC()
	result := Rotation{Enabled: true, KeepDays: m.cfg.KeepDays, KeepLast: m.cfg.KeepLast, State: "ok", LastRun: &now, Managed: report.Managed, Removed: report.Removed}
	if err != nil {
		result.State = "failed"
		m.log.Warn("backup rotation incomplete", "removed", report.Removed, "error", err)
	} else {
		result.Bytes = report.Bytes
		m.log.Info("backup rotation finished", "checked", result.Managed, "removed", result.Removed, "removed_bytes", result.Bytes)
	}
	m.mu.Lock()
	m.status.Rotation = result
	m.mu.Unlock()
}
