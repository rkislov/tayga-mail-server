package center

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/tayga/tms/internal/backup/database"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

const historyLimit = 100

type Target struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
	path string
}
type Job struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	Trigger    string     `json:"trigger"`
	Target     string     `json:"target"`
	State      string     `json:"state"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Bytes      int64      `json:"bytes"`
	Error      string     `json:"error"`
	Verified   bool       `json:"verified"`
	CanVerify  bool       `json:"can_verify"`
	Removed    int        `json:"removed"`
	SourceID   string     `json:"source_id,omitempty"`
}

type ledger struct {
	Digests  map[string]string `json:"digests,omitempty"`
	Schedule Schedule          `json:"schedule"`
	NextRun  *time.Time        `json:"next_run,omitempty"`
	History  []Job             `json:"history"`
}

type Status struct {
	Available bool       `json:"available"`
	Reason    string     `json:"reason"`
	Driver    string     `json:"driver"`
	Running   bool       `json:"running"`
	Targets   []Target   `json:"targets"`
	Minimum   Retention  `json:"minimum"`
	Schedule  Schedule   `json:"schedule"`
	NextRun   *time.Time `json:"next_run,omitempty"`
	History   []Job      `json:"history"`
}

type Notify func(ctx context.Context, target, kind, code string)

type Center struct {
	ctx     context.Context
	store   *storage.Store
	db      config.StorageConfig
	mail    string
	policy  config.ReliabilityConfig
	log     *slog.Logger
	notify  Notify
	targets []Target
	minimum Retention
	reason  string
	// Held from job acceptance through durable completion, including
	// automatic rotation. Readers use the last committed SQL record.
	busy sync.Mutex
}

func New(ctx context.Context, cfg *config.Config, store *storage.Store, log *slog.Logger, notify Notify) *Center {
	p := cfg.Reliability
	c := &Center{ctx: ctx, store: store, db: cfg.Storage, mail: cfg.Mailstore.Root, policy: p, log: log, notify: notify,
		minimum: Retention{max(1, p.KeepLast), p.KeepDays}, targets: []Target{}}
	if p.BackupDir != "" {
		c.targets = append(c.targets, Target{"local", "Local", "local", p.BackupDir})
	}
	for _, m := range p.BackupMounts {
		c.targets = append(c.targets, Target{m.ID, m.Name, "mounted", m.Dir})
	}
	switch {
	case cfg.Cluster.Role != "" || cfg.Cluster.RuntimeWorkspace || (cfg.HA.Mode != "" && cfg.HA.Mode != "none"):
		c.reason = "unsupported_topology"
	case cfg.Mailstore.ObjectStore.Enabled || (cfg.Storage.Driver != "postgres" && cfg.Storage.Driver != "sqlite") || p.KeepLast > 10000:
		c.reason = "unsupported_storage"
	case len(c.targets) == 0:
		c.reason = "not_configured"
	case !database.Available(cfg.Storage.Driver):
		c.reason = "tools_missing"
	}
	return c
}

func (c *Center) target(id string) (Target, bool) {
	for _, t := range c.targets {
		if t.ID == id {
			return t, true
		}
	}
	return Target{}, false
}

// The existing settings table is used as a single atomic ledger. This key is
// outside the configuration editor's allowlist and contains no paths or DSNs.
func (c *Center) load(ctx context.Context) (ledger, error) {
	var l ledger
	raw, found, err := c.store.GetSetting(ctx, storage.BackupCenterKey)
	if err != nil {
		return l, err
	}
	if !found {
		l.History = []Job{}
		l.Schedule = Schedule{Frequency: "daily", Time: "03:00", Timezone: "UTC", KeepLast: c.minimum.KeepLast, KeepDays: c.minimum.KeepDays}
		if len(c.targets) > 0 {
			l.Schedule.Target = c.targets[0].ID
		}
		return l, nil
	}
	err = json.Unmarshal([]byte(raw), &l)
	return l, err
}

func (c *Center) save(ctx context.Context, l ledger) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return c.store.PutSetting(ctx, storage.BackupCenterKey, string(b))
}

func (c *Center) Status(ctx context.Context) (Status, error) {
	l, err := c.load(ctx)
	if err != nil {
		return Status{}, err
	}
	running := false
	for i, j := range l.History {
		if j.State == "running" {
			running = true
		}
		if _, ok := c.target(j.Target); !ok || c.reason != "" {
			l.History[i].CanVerify = false
		}
	}
	return Status{Available: c.reason == "", Reason: c.reason, Driver: c.db.Driver, Running: running, Targets: c.targets, Minimum: c.minimum, Schedule: l.Schedule, NextRun: l.NextRun, History: l.History}, nil
}

func (c *Center) SetSchedule(ctx context.Context, s Schedule) error {
	if !c.busy.TryLock() {
		return ErrBusy
	}
	defer c.busy.Unlock()
	l, err := c.load(ctx)
	if err != nil {
		return err
	}
	if s.Enabled && (c.reason != "" || c.ctx.Err() != nil) {
		return ErrUnavailable
	}
	if _, ok := c.target(s.Target); !ok && (s.Enabled || s.Target != l.Schedule.Target) {
		return ErrInvalid
	}
	next, err := s.next(time.Now(), c.minimum)
	if err != nil {
		return err
	}
	l.Schedule, l.NextRun = s, next
	return c.save(ctx, l)
}

func (c *Center) Create(ctx context.Context, target string) error {
	if target == "" {
		return ErrInvalid
	}
	return c.start(ctx, time.Now().UTC(), target, "")
}
func (c *Center) Verify(ctx context.Context, id string) error {
	if id == "" {
		return ErrInvalid
	}
	return c.start(ctx, time.Now().UTC(), "", id)
}

// Run is owned by the server runtime. It waits for the worker on shutdown.
// A missed slot is caught up once, not once for every day the server was down.
func (c *Center) Run() {
	if c.reason == "unsupported_topology" {
		return
	}
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for c.ctx.Err() == nil {
		if err := c.start(c.ctx, time.Now().UTC(), "", ""); err != nil && !errors.Is(err, ErrBusy) && c.ctx.Err() == nil {
			c.log.Warn("backup scheduler unavailable", "error", err)
		}
		select {
		case <-ticker.C:
		case <-c.ctx.Done():
		}
	}
	c.busy.Lock()
	c.busy.Unlock()
}

func (l *ledger) add(j Job) {
	if len(l.History) >= historyLimit {
		delete(l.Digests, l.History[len(l.History)-1].ID)
	}
	l.History = append([]Job{j}, l.History[:min(len(l.History), historyLimit-1)]...)
}

func (c *Center) start(ctx context.Context, now time.Time, target, id string) error {
	if !c.busy.TryLock() {
		return ErrBusy
	}
	handedOff := false
	defer func() {
		if !handedOff {
			c.busy.Unlock()
		}
	}()
	if c.ctx.Err() != nil {
		return ErrUnavailable
	}
	l, err := c.load(ctx)
	if err != nil {
		return err
	}
	scheduled := target == "" && id == ""
	if !scheduled && c.reason != "" {
		return ErrUnavailable
	}
	// No worker holds the single-server lock. A persisted running entry
	// belongs to an interrupted process and must not be replayed as success.
	if len(l.History) > 0 && l.History[0].State == "running" {
		old := &l.History[0]
		old.State, old.Error, old.FinishedAt = "interrupted", "interrupted", &now
		if err := c.save(ctx, l); err != nil {
			return err
		}
		c.report(ctx, *old)
	}
	j := Job{ID: storage.NewID(), Kind: "create", Trigger: "manual", Target: target, State: "running", StartedAt: now}
	if scheduled {
		s := l.Schedule
		if !s.Enabled || l.NextRun == nil || l.NextRun.After(now) {
			return nil
		}
		j.Trigger, j.Target = "schedule", s.Target
		// Validate retention against the current bootstrap on every run.
		// Tightening the policy can only preserve more existing copies.
		s.KeepLast = max(s.KeepLast, c.minimum.KeepLast)
		s.KeepDays = max(s.KeepDays, c.minimum.KeepDays)
		l.NextRun, err = s.next(now, c.minimum)
		if err != nil {
			return err
		}
		l.Schedule = s
	} else if id != "" {
		idx := slices.IndexFunc(l.History, func(h Job) bool { return h.ID == id && h.Kind == "create" && h.State == "ok" && h.CanVerify })
		if idx < 0 {
			return ErrInvalid
		}
		src := l.History[idx]
		j.Kind, j.SourceID, j.Target, j.Bytes = "verify", src.ID, src.Target, src.Bytes
	}
	dst, ok := c.target(j.Target)
	if !ok && !scheduled {
		return ErrInvalid
	}
	sourceDigest := l.Digests[j.SourceID]
	l.add(j)
	if err := c.save(ctx, l); err != nil {
		return err
	}
	handedOff = true
	go func() { defer c.busy.Unlock(); c.execute(l, dst, sourceDigest) }()
	return nil
}

func (c *Center) report(ctx context.Context, j Job) {
	c.log.Info("backup operation", "id", j.ID, "kind", j.Kind, "target", j.Target, "state", j.State, "error", j.Error, "bytes", j.Bytes, "removed", j.Removed)
	if c.notify != nil {
		c.notify(ctx, j.Target, j.Kind, j.Error)
	}
}
