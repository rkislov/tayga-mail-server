package tlsutil

import (
	"context"
	"github.com/tayga/tms/internal/config"
	"time"
)

// NewReadOnlyManager reads the shared public certificate without publishing a
// second certificate catalog. Every backend reloads the same pair periodically.
func NewReadOnlyManager(ctx context.Context, cfg *config.Config) (*Manager, error) {
	m := &Manager{cfg: cfg}
	if !cfg.TLSEnabled() {
		return m, nil
	}
	if err := m.reloadFromDisk(); err != nil {
		return nil, err
	}
	go func() {
		timer := time.NewTicker(5 * time.Second)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				_ = m.reloadFromDisk()
			}
		}
	}()
	return m, nil
}
