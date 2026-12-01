package imapserver

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/tayga/tms/internal/pgnotify"
)

const idleNotifyChannel = "tayga_idle"

// PGBus fans IMAP IDLE wakeups across Tayga nodes that share a Postgres DSN.
// Uses a schema-scoped LISTEN/NOTIFY channel. Payload: nodeID\temail\tmailbox.
type PGBus struct {
	hub     *Hub
	db      *sql.DB
	dsn     string
	nodeID  string
	log     *slog.Logger
	mu      sync.RWMutex
	channel string
	ctx     context.Context
}

// NewPGBus creates a cluster bus. dsn must be a lib/pq connection string.
// db is used for NOTIFY (may be the shared store pool); LISTEN uses a dedicated connection.
func NewPGBus(hub *Hub, db *sql.DB, dsn string, log *slog.Logger) *PGBus {
	if log == nil {
		log = slog.Default()
	}
	return &PGBus{
		hub:    hub,
		db:     db,
		dsn:    dsn,
		nodeID: uuid.NewString(),
		log:    log,
	}
}

// NodeID returns this process's bus identity (used to ignore echo).
func (b *PGBus) NodeID() string { return b.nodeID }

// Publish implements ClusterPublisher.
func (b *PGBus) Publish(email, mailbox string) {
	if b == nil || b.db == nil {
		return
	}
	b.mu.RLock()
	channel, parent := b.channel, b.ctx
	b.mu.RUnlock()
	if channel == "" || parent == nil || parent.Err() != nil {
		return
	}
	payload := encodeIdlePayload(b.nodeID, email, mailbox)
	if payload == "" {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	if _, err := b.db.ExecContext(ctx, `SELECT pg_notify($1, $2)`, channel, payload); err != nil {
		b.log.Debug("idle cluster notify failed", "err", err)
	}
}

// Start listens for peer notifications until ctx is cancelled.
func (b *PGBus) Start(ctx context.Context) error {
	if b == nil || b.hub == nil || b.db == nil || b.dsn == "" {
		return fmt.Errorf("pg idle bus: store, hub and dsn required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var schema string
	checkCtx, stop := context.WithTimeout(ctx, 5*time.Second)
	err := b.db.QueryRowContext(checkCtx, `SELECT current_schema()`).Scan(&schema)
	stop()
	if err != nil {
		return err
	}
	// PostgreSQL notification channels are database-wide, not schema-local.
	channel := fmt.Sprintf("%s_%x", idleNotifyChannel, sha256.Sum256([]byte(schema)))
	channel = channel[:len(idleNotifyChannel)+1+32]
	b.mu.Lock()
	if b.ctx != nil {
		b.mu.Unlock()
		return fmt.Errorf("pg idle bus: already started")
	}
	b.channel = channel
	b.ctx = ctx
	b.mu.Unlock()
	b.hub.busState(false)
	listener, err := pgnotify.Start(ctx, b.dsn, channel, func(event pq.ListenerEventType, err error) {
		if err != nil {
			b.log.Debug("idle cluster listener event", "event", int(event), "err", err)
		}
		if event == pq.ListenerEventDisconnected {
			b.hub.busState(false)
		}
	})
	if err != nil {
		b.hub.busState(false)
		return err
	}
	b.hub.busState(true)
	b.log.Info("imap idle cluster bus started", "channel", channel, "node", b.nodeID)
	go func() {
		defer listener.Close()
		defer b.hub.busState(false)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		// At most one Ping can wait on the connection; cancellation closes it.
		ping := make(chan error, 1)
		pending := false
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !pending {
					pending = true
					go func() { ping <- listener.Ping() }()
				}
			case err := <-ping:
				pending = false
				if err != nil {
					b.hub.busState(false)
				} else {
					b.hub.busHealthy()
				}
			case n, ok := <-listener.Notify:
				if !ok {
					return
				}
				if n == nil {
					b.hub.busState(true)
					continue
				}
				node, email, mailbox, ok := decodeIdlePayload(n.Extra)
				if ok && node != b.nodeID {
					b.hub.NotifyRemote(email, mailbox)
				}
			}
		}
	}()
	return nil
}

func encodeIdlePayload(nodeID, email, mailbox string) string {
	nodeID = strings.TrimSpace(nodeID)
	email = strings.TrimSpace(email)
	mailbox = strings.TrimSpace(mailbox)
	if nodeID == "" || email == "" || mailbox == "" {
		return ""
	}
	if strings.ContainsAny(nodeID, "\t\n") || strings.ContainsAny(email, "\t\n") || strings.ContainsAny(mailbox, "\t\n") {
		return ""
	}
	s := nodeID + "\t" + email + "\t" + mailbox
	if len(s) > 7900 { // Postgres NOTIFY payload limit is 8000 bytes
		return ""
	}
	return s
}

func decodeIdlePayload(extra string) (nodeID, email, mailbox string, ok bool) {
	parts := strings.SplitN(extra, "\t", 3)
	if len(parts) != 3 {
		return "", "", "", false
	}
	nodeID, email, mailbox = parts[0], parts[1], parts[2]
	if nodeID == "" || email == "" || mailbox == "" {
		return "", "", "", false
	}
	return nodeID, email, mailbox, true
}
