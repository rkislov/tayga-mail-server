package storage

import (
	"context"
	"database/sql"
)

type SIPQueueCall struct {
	ID, TenantID, Extension string
	QueuedAtMS              int64
	Answered                bool
	WaitMS, TalkMS          int64
	WrapUp                  *SIPQueueWrapUp
}

type SIPQueueCallAgent struct {
	Extension string
	Answered  bool
}

type SIPQueueStats struct {
	Queues []SIPQueueStatsRow `json:"queues"`
	Agents []SIPQueueStatsRow `json:"agents"`
}

type SIPQueueStatsRow struct {
	Extension     string `json:"extension"`
	Name          string `json:"name,omitempty"`
	UserID        string `json:"-"`
	Answered      int64  `json:"answered"`
	Missed        int64  `json:"missed"`
	AverageWaitMS *int64 `json:"average_wait_ms"`
	AverageTalkMS *int64 `json:"average_talk_ms"`
}

func (s *Store) SaveSIPQueueCall(ctx context.Context, call SIPQueueCall, agents map[string]SIPQueueCallAgent) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.saveSIPQueueCall(ctx, tx, call, agents); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) saveSIPQueueCall(ctx context.Context, tx *sql.Tx, call SIPQueueCall, agents map[string]SIPQueueCallAgent) error {
	inserted, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO sip_queue_calls
		(id,tenant_id,queue_extension,queued_at_ms,answered,wait_ms,talk_ms) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT (id) DO NOTHING`), call.ID, call.TenantID, call.Extension, call.QueuedAtMS, call.Answered, call.WaitMS, call.TalkMS)
	if err != nil {
		return err
	}
	count, err := inserted.RowsAffected()
	if err != nil || count == 0 {
		return err
	}
	for userID, agent := range agents {
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO sip_queue_call_agents
			(call_id,user_id,agent_extension,answered) VALUES (?,?,?,?)`), call.ID, userID, agent.Extension, agent.Answered); err != nil {
			return err
		}
	}
	if wrap := call.WrapUp; wrap != nil {
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO sip_queue_wrapups
            (call_id,tenant_id,user_id,caller,until_ms) VALUES (?,?,?,?,?)`), call.ID, call.TenantID, wrap.UserID, wrap.Caller, wrap.UntilMS); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) SIPQueueStats(ctx context.Context, tenantID string, fromMS, toMS int64) (SIPQueueStats, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`WITH calls AS (
		SELECT id,queue_extension,queued_at_ms,answered,wait_ms,talk_ms
		FROM sip_queue_calls WHERE tenant_id=? AND queued_at_ms>=? AND queued_at_ms<?
	), offers AS (
		SELECT a.user_id, a.answered, c.wait_ms, c.talk_ms,
			FIRST_VALUE(a.agent_extension) OVER (PARTITION BY a.user_id ORDER BY c.queued_at_ms DESC, c.id DESC) AS last_extension
		FROM calls c JOIN sip_queue_call_agents a ON a.call_id=c.id
	)
	SELECT FALSE,queue_extension,'','',
		COUNT(CASE WHEN answered THEN 1 END), COUNT(CASE WHEN NOT answered THEN 1 END),
		SUM(CASE WHEN answered THEN wait_ms ELSE 0 END), SUM(CASE WHEN answered THEN talk_ms ELSE 0 END)
	FROM calls GROUP BY queue_extension
	UNION ALL
	SELECT TRUE,COALESCE(e.extension,o.last_extension),COALESCE(NULLIF(u.display_name,''),u.email,''),o.user_id,
		COUNT(CASE WHEN o.answered THEN 1 END), COUNT(CASE WHEN NOT o.answered THEN 1 END),
		SUM(CASE WHEN o.answered THEN o.wait_ms ELSE 0 END), SUM(CASE WHEN o.answered THEN o.talk_ms ELSE 0 END)
	FROM offers o LEFT JOIN users u ON u.id=o.user_id AND u.tenant_id=?
	LEFT JOIN sip_extensions e ON e.user_id=u.id AND e.tenant_id=u.tenant_id
	GROUP BY o.user_id,o.last_extension,e.extension,u.display_name,u.email`), tenantID, fromMS, toMS, tenantID)
	if err != nil {
		return SIPQueueStats{}, err
	}
	defer rows.Close()
	stats := SIPQueueStats{Queues: []SIPQueueStatsRow{}, Agents: []SIPQueueStatsRow{}}
	for rows.Next() {
		var isAgent bool
		var line SIPQueueStatsRow
		var waitMS, talkMS int64
		if err := rows.Scan(&isAgent, &line.Extension, &line.Name, &line.UserID, &line.Answered, &line.Missed, &waitMS, &talkMS); err != nil {
			return SIPQueueStats{}, err
		}
		if line.Answered > 0 {
			wait, talk := waitMS/line.Answered, talkMS/line.Answered
			line.AverageWaitMS, line.AverageTalkMS = &wait, &talk
		}
		if isAgent {
			stats.Agents = append(stats.Agents, line)
		} else {
			stats.Queues = append(stats.Queues, line)
		}
	}
	return stats, rows.Err()
}
