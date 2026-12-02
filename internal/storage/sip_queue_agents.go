package storage

import (
	"context"
	"database/sql"
	"errors"
)

type SIPQueueMembership struct {
	Joined bool `json:"joined"`
	Paused bool `json:"paused"`
}

type SIPQueueAgent struct {
	UserID, Name string
	Memberships  map[string]SIPQueueMembership
}

func (s *Store) SIPQueueMemberships(ctx context.Context, tenantID, userID string) (map[string]SIPQueueMembership, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT queue_extension,joined,paused FROM sip_queue_agents WHERE tenant_id=? AND user_id=?`), tenantID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	memberships := make(map[string]SIPQueueMembership)
	for rows.Next() {
		var extension string
		var state SIPQueueMembership
		if err := rows.Scan(&extension, &state.Joined, &state.Paused); err != nil {
			return nil, err
		}
		memberships[extension] = state
	}
	return memberships, rows.Err()
}

func (s *Store) SIPQueueMembership(ctx context.Context, tenantID, userID, queue string, defaultJoined bool) (SIPQueueMembership, error) {
	var state SIPQueueMembership
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT joined,paused FROM sip_queue_agents WHERE tenant_id=? AND user_id=? AND queue_extension=?`), tenantID, userID, queue).Scan(&state.Joined, &state.Paused)
	if errors.Is(err, sql.ErrNoRows) {
		return SIPQueueMembership{Joined: defaultJoined}, nil
	}
	return state, err
}

func (s *Store) SetSIPQueueMembership(ctx context.Context, tenantID, userID, queue string, state SIPQueueMembership) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO sip_queue_agents (tenant_id,user_id,queue_extension,joined,paused)
		VALUES (?,?,?,?,?) ON CONFLICT (tenant_id,user_id,queue_extension) DO UPDATE SET joined=excluded.joined,paused=excluded.paused`), tenantID, userID, queue, state.Joined, state.Paused)
	return err
}

func (s *Store) SIPQueueAgents(ctx context.Context, tenantID string) (map[string]SIPQueueAgent, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT e.extension,u.id,COALESCE(NULLIF(u.display_name,''),u.email),
		COALESCE(m.queue_extension,''),COALESCE(m.joined,FALSE),COALESCE(m.paused,FALSE)
		FROM sip_extensions e
		JOIN users u ON e.user_id=u.id AND e.tenant_id=u.tenant_id
		LEFT JOIN sip_queue_agents m ON e.tenant_id=m.tenant_id AND e.user_id=m.user_id
		WHERE e.tenant_id=? AND u.enabled AND u.auth_source<>'resource'`), tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	agents := make(map[string]SIPQueueAgent)
	for rows.Next() {
		var extension, queue, userID, name string
		var state SIPQueueMembership
		if err := rows.Scan(&extension, &userID, &name, &queue, &state.Joined, &state.Paused); err != nil {
			return nil, err
		}
		agent, found := agents[extension]
		if !found {
			agent = SIPQueueAgent{UserID: userID, Name: name, Memberships: make(map[string]SIPQueueMembership)}
			agents[extension] = agent
		}
		if queue != "" {
			agent.Memberships[queue] = state
		}
	}
	return agents, rows.Err()
}
