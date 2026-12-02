package chat

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/tayga/tms/internal/pgnotify"
)

const chatNotifyChannel = "tayga_chat_posts"

// StartCluster delivers committed posts to WebSockets on every backend. NOTIFY
// contains identifiers only; the post is loaded after commit and the socket
// rechecks tenant, channel membership and authentication before sending it.
// On a connection gap subscribers are closed so clients resync REST history.
func (s *Service) StartCluster(ctx context.Context, dsn string) error {
	if !s.postgres || strings.TrimSpace(dsn) == "" {
		return errors.New("chat cluster requires a PostgreSQL DSN")
	}
	installation, err := s.clusterInstallation(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.clusterStarted {
		s.mu.Unlock()
		return errors.New("chat cluster already started")
	}
	s.clusterStarted = true
	s.mu.Unlock()
	listener, err := pgnotify.Start(ctx, dsn, chatNotifyChannel, func(event pq.ListenerEventType, err error) {
		switch event {
		case pq.ListenerEventDisconnected:
			slog.Warn("chat notification listener disconnected", "error", err)
			s.clusterState(false, "listener_disconnected")
		case pq.ListenerEventReconnected:
			s.clusterState(true)
		}
	})
	if err != nil {
		s.mu.Lock()
		s.clusterStarted = false
		s.mu.Unlock()
		return err
	}
	s.clusterState(true)
	go func() {
		defer listener.Close()
		defer s.clusterState(false, "shutdown")
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		lastCleanup := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if time.Since(lastCleanup) > 15*time.Minute {
					cleanCtx, stop := context.WithTimeout(ctx, 5*time.Second)
					_, _ = s.db.ExecContext(cleanCtx, `DELETE FROM chat_cluster_events WHERE created_at < $1`, time.Now().Add(-24*time.Hour).Unix())
					stop()
					lastCleanup = time.Now()
				}
				if err := listener.Ping(); err != nil {
					slog.Warn("chat notification listener ping failed", "error", err)
					s.clusterState(false, "listener_ping")
				} else {
					s.clusterState(true)
				}
			case notification, ok := <-listener.Notify:
				if !ok {
					return
				}
				if notification == nil {
					// lib/pq signals a reconnect gap even when a disconnect was
					// brief. Existing streams cannot assume no events were lost.
					s.clusterState(false, "notification_gap")
					s.clusterState(true)
					continue
				}
				parts := strings.Split(notification.Extra, "\t")
				if len(parts) != 3 || parts[0] != installation || parts[1] == s.nodeID {
					continue
				}
				id := parts[2]
				if strings.HasPrefix(id, "event:") {
					queryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
					var raw string
					err := s.db.QueryRowContext(queryCtx, `SELECT payload FROM chat_cluster_events WHERE id=$1 AND installation_id=$2`, strings.TrimPrefix(id, "event:"), installation).Scan(&raw)
					cancel()
					var event Event
					if err != nil || json.Unmarshal([]byte(raw), &event) != nil {
						s.clusterState(false, "event_load")
						s.clusterState(true)
						continue
					}
					_ = s.publishLocal(event)
					continue
				}
				if len(id) != 26 {
					continue
				}
				queryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				post, err := scanPost(s.db.QueryRowContext(queryCtx, s.q(`SELECT `+postColumns+` FROM chat_posts WHERE id=?`), id))
				cancel()
				if err != nil {
					// Losing a referenced event also requires history resync.
					s.clusterState(false, "post_load")
					s.clusterState(true)
					continue
				}
				s.broadcast(post)
			}
		}
	}()
	return nil
}

func (s *Service) clusterInstallation(ctx context.Context) (string, error) {
	s.mu.Lock()
	id := s.installationID
	s.mu.Unlock()
	if id != "" {
		return id, nil
	}
	id, err := s.ServerID(ctx)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	s.installationID = id
	s.mu.Unlock()
	return id, nil
}

func (s *Service) clusterState(ready bool, reason ...string) {
	s.mu.Lock()
	s.clusterReady = ready
	closed := 0
	if !ready {
		for ch := range s.subscribers {
			close(ch)
			delete(s.subscribers, ch)
			closed++
		}
	}
	s.mu.Unlock()
	if closed > 0 {
		why := "cluster_unavailable"
		if len(reason) > 0 {
			why = reason[0]
		}
		slog.Warn("chat event streams closed", "reason", why, "count", closed)
	}
}

// ClusterReady reports whether live sockets can rely on the event bus.
func (s *Service) ClusterReady() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.clusterStarted || s.clusterReady
}

// Store event payloads in SQL; the database-wide channel carries identifiers only.
func (s *Service) publishClusterEvent(ctx context.Context, event Event) error {
	raw, err := json.Marshal(event)
	if err != nil {
		return err
	}
	installation, err := s.clusterInstallation(ctx)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	id := newID()
	if _, err = tx.ExecContext(ctx, `INSERT INTO chat_cluster_events(id,installation_id,payload,created_at) VALUES($1,$2,$3,extract(epoch FROM clock_timestamp())::bigint)`, id, installation, string(raw)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `SELECT pg_notify($1,$2)`, chatNotifyChannel, installation+"\t"+s.nodeID+"\tevent:"+id); err != nil {
		return err
	}
	return tx.Commit()
}
