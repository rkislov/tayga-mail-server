package chat

import "encoding/json"

// Callers authenticate before enqueuing activity. Socket delivery also checks
// policy before calling TouchSession.
// This statement changes no authorization, expiry, or membership fields. Each
// caller waits for the write and observes its error, just as with a direct UPDATE.
func (s *Service) querySessionTouches(b *socketAuthorizationBatch) error {
	type input struct {
		ID string `json:"id"`
		At int64  `json:"seen_at"`
	}
	inputs := make([]input, len(b.requests))
	for i, r := range b.requests {
		inputs[i] = input{r.token, r.now}
	}
	raw, err := json.Marshal(inputs)
	if err != nil {
		return err
	}
	// Duplicate heartbeat/delivery callers may name the same session. Use one
	// timestamp per ID so the UPDATE target is unambiguous. The minute interval
	// and absolute expiry predicate remain identical to TouchSession's old SQL.
	_, err = s.db.ExecContext(b.ctx, `UPDATE chat_sessions AS cs
 SET last_activity_at=requested.seen_at
 FROM (
  SELECT existing.session_id,MAX(input.seen_at) AS seen_at
  FROM json_to_recordset($1::json) AS input(id text,seen_at bigint)
  JOIN chat_sessions existing ON existing.session_id=input.id
  WHERE existing.last_activity_at<input.seen_at-60000 AND existing.expires_at>input.seen_at
  GROUP BY existing.session_id
 ) requested
 WHERE cs.session_id=requested.session_id
 AND cs.last_activity_at<requested.seen_at-60000 AND cs.expires_at>requested.seen_at`, string(raw))
	return err
}
