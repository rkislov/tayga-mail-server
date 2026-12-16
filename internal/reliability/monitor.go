// Package reliability monitors local disk space, verified backups and
// persistent FlowSync incidents independently of the admin dashboard.
package reliability

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/ha"
	"github.com/tayga/tms/internal/notify"
	"github.com/tayga/tms/internal/storage"
)

type Rotation struct {
	Enabled  bool       `json:"enabled"`
	KeepLast int        `json:"keep_last"`
	KeepDays int        `json:"keep_days"`
	State    string     `json:"state"`
	LastRun  *time.Time `json:"last_run,omitempty"`
	Managed  int        `json:"managed"`
	Removed  int        `json:"removed"`
	Bytes    int64      `json:"bytes"`
}

type SyncGroup struct {
	UserID   string    `json:"user_id"`
	Email    string    `json:"email"`
	Protocol string    `json:"protocol"`
	Since    time.Time `json:"since"`
	Last     time.Time `json:"last"`
	Failures int       `json:"failures"`
}

type Snapshot struct {
	CheckedAt      time.Time   `json:"checked_at"`
	Disks          []Disk      `json:"disks"`
	MinFreeBytes   uint64      `json:"min_free_bytes"`
	MinFreePercent int         `json:"min_free_percent"`
	Rotation       Rotation    `json:"rotation"`
	SyncAvailable  bool        `json:"sync_available"`
	Sync           []SyncGroup `json:"sync"`
	SyncTotal      int         `json:"sync_total"`
}

type Monitor struct {
	// HistoryReady is set before Run when the local diagnostics writer owns
	// the source. Sharded workspaces read the journal of the mail backends.
	HistoryReady func() bool
	syncEnabled  bool
	cfg          config.ReliabilityConfig
	volumes      []volume
	node         string
	store        *storage.Store
	hub          *notify.Hub
	admins       func() []string
	leader       ha.Gate
	log          *slog.Logger
	mu           sync.RWMutex
	status       Snapshot
}

func New(cfg *config.Config, store *storage.Store, hub *notify.Hub, admins func() []string, leader ha.Gate, log *slog.Logger) *Monitor {
	node := cfg.Cluster.NodeID
	if node == "" {
		node, _ = os.Hostname()
	}
	r := cfg.Reliability
	status := Snapshot{MinFreeBytes: r.MinFreeBytes, MinFreePercent: r.MinFreePercent, Rotation: Rotation{
		Enabled: r.RotateBackups, KeepLast: r.KeepLast, KeepDays: r.KeepDays, State: "off",
	}}
	if r.RotateBackups {
		status.Rotation.State = "pending"
	}
	return &Monitor{cfg: r, syncEnabled: cfg.FlowSync.Enabled, volumes: volumes(cfg), node: node, store: store, hub: hub, admins: admins, leader: leader, log: log, status: status}
}

// Published slices are immutable. Requests never probe disks or read SQL.
func (m *Monitor) Snapshot() *Snapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.status.CheckedAt.IsZero() {
		return nil
	}
	s := m.status
	return &s
}

func (m *Monitor) Run(ctx context.Context) {
	var workers sync.WaitGroup
	if m.cfg.RotateBackups {
		workers.Go(func() { m.rotateLoop(ctx) })
	}
	defer workers.Wait()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for ctx.Err() == nil {
		m.check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// A changed set of affected users/protocols produces at most one alert per
// poll. Neither a growing failure count nor another folder causes a repeat.
func groupSync(rows []storage.SyncIncident) ([]SyncGroup, string) {
	groups := make(map[string]SyncGroup)
	for _, i := range rows {
		k := i.UserID + "\x00" + i.Protocol
		g, ok := groups[k]
		if !ok {
			g = SyncGroup{UserID: i.UserID, Email: i.Email, Protocol: i.Protocol, Since: i.Since}
		}
		if i.Since.Before(g.Since) {
			g.Since = i.Since
		}
		if i.Last.After(g.Last) {
			g.Last = i.Last
		}
		g.Failures += i.Failures
		groups[k] = g
	}
	out := make([]SyncGroup, 0, len(groups))
	keys := make([]string, 0, len(groups))
	for k, g := range groups {
		keys = append(keys, k)
		out = append(out, g)
	}
	if len(keys) == 0 {
		return out, ""
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		fmt.Fprintf(h, "%q\n", k)
	}
	sort.Slice(out, func(a, b int) bool {
		i, j := out[a], out[b]
		if !i.Last.Equal(j.Last) {
			return i.Last.After(j.Last)
		}
		if i.Email != j.Email {
			return i.Email < j.Email
		}
		return i.Protocol < j.Protocol
	})
	return out, fmt.Sprintf("%x", h.Sum(nil))
}

func (m *Monitor) check(ctx context.Context) {
	wasLow := map[string]bool{}
	if prev := m.Snapshot(); prev != nil {
		for _, d := range prev.Disks {
			wasLow[d.Role] = d.State == "low"
		}
	}
	disks := make([]Disk, 0, len(m.volumes))
	for _, v := range m.volumes {
		disks = append(disks, inspectVolume(v, m.cfg, wasLow[v.role]))
	}
	started := time.Now().UTC()
	ready := m.syncEnabled && (m.HistoryReady == nil || m.HistoryReady())
	var rows []storage.SyncIncident
	var err error
	if ready {
		read, cancel := context.WithTimeout(ctx, 10*time.Second)
		rows, err = m.store.SyncIncidents(read)
		cancel()
	}
	groups, signature := groupSync(rows)
	m.mu.Lock()
	m.status.Disks, m.status.CheckedAt = disks, started
	m.status.SyncAvailable = ready && err == nil
	m.status.SyncTotal = len(groups)
	m.status.Sync = groups[:min(20, len(groups))]
	m.mu.Unlock()
	if !m.leader.IsLeader() || ctx.Err() != nil {
		return
	}
	key, body := diskProblems(disks)
	m.alert(ctx, started, "disk/"+m.node, key, "Проверьте диски сервера", body, "Свободное место в норме")
	if state := m.rotationStatus().State; state == "ok" || state == "failed" {
		failed := ""
		if state == "failed" {
			failed = "failed"
		}
		m.alert(ctx, started, "rotation/"+m.node, failed, "Ошибка ротации резервных копий",
			"Проверьте журнал сервера и целостность копий.", "Ротация резервных копий возобновлена")
	}
	if err != nil {
		m.log.Warn("cannot read FlowSync incidents", "error", err)
		return // A failed observation is not a recovery.
	}
	if !ready {
		return
	}
	m.alert(ctx, started, "flowsync", signature, "Повторные сбои синхронизации FlowSync",
		fmt.Sprintf("Активных проблем — %d. Подробности в разделе «Состояние сервера».", len(groups)),
		"Синхронизация FlowSync восстановлена")
}

func (m *Monitor) alert(ctx context.Context, at time.Time, scope, key, title, body, clear string) {
	if key == "" {
		title, body = clear, ""
	}
	ev := notify.Event{ID: "health-" + storage.NewID(), Kind: notify.KindSystem, Title: title, Body: body, Href: "admin", CreatedAt: at}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	users, err := m.store.CommitReliabilityAlert(ctx, scope, key, m.admins(), storage.UserNotification{
		EventID: ev.ID, CreatedAt: at, Payload: string(notify.Marshal(ev)),
	}, notify.PushPayload(ev))
	if err != nil && ctx.Err() != context.Canceled {
		m.log.Warn("reliability notification failed", "scope", scope, "condition", title, "error", err)
	}
	if len(users) > 0 {
		m.log.Info("reliability transition", "scope", scope, "active", key != "", "recipients", len(users))
		for _, user := range users {
			m.hub.DeliverCommitted(user, ev)
		}
	}
}

// BackupResult records one incident per target and operation. A successful
// check of an older backup must not clear a failed creation or rotation.
func (m *Monitor) BackupResult(ctx context.Context, target, kind, failure string) {
	title := map[string]string{"create": "Создание копии", "verify": "Проверка копии", "rotate": "Ротация копий"}[kind]
	m.alert(ctx, time.Now().UTC(), "backup/"+target+"/"+kind, failure, title+" — ошибка",
		"Хранилище "+target+". Подробности в истории резервного копирования.", title+" — восстановлено ("+target+")")
}
