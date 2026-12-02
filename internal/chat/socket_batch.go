package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

const socketAuthorizationBatchSize = 256

// Eight 256-row statements keep the bounded 2048-row in-flight budget.
// The short gathering window amortizes SQL round trips without caching any
// authorization; the database snapshot is taken only after the wait.
const socketAuthorizationBatchWait = 4 * time.Millisecond
const socketAuthorizationBatchConcurrency = 8

type socketAuthorizationResult struct {
	value SocketAuthorization
	err   error
}
type socketAuthorizationRequest struct {
	token, channel, scope string
	now                   int64
	result                chan socketAuthorizationResult
}
type socketAuthorizationBatch struct {
	requests []*socketAuthorizationRequest
	ctx      context.Context
	cancel   context.CancelFunc
	timer    *time.Timer
	slots    chan struct{}
	touch    bool // activity updates have a separate pending batch
	active   int  // protected by Service.socketBatchMu
	started  bool // protected by Service.socketBatchMu
}

// Coalesce simultaneous reads, not permissions or events. Every batch executes
// a fresh SELECT; no authorization result is retained for another request.
func (s *Service) readSocketAuthorizationBatch(ctx context.Context, token, channel string) (SocketAuthorization, error) {
	return s.submitSocketBatch(ctx, token, channel, false, 0)
}

// Authorization reads and activity writes share bounded DB concurrency, but
// never a pending batch or result. No activity update is deferred past return.
func (s *Service) submitSocketBatch(ctx context.Context, token, channel string, touch bool, now int64) (SocketAuthorization, error) {
	if err := ctx.Err(); err != nil {
		return SocketAuthorization{}, err
	}
	r := &socketAuthorizationRequest{token: token, channel: channel, scope: DomainScope(ctx), now: now, result: make(chan socketAuthorizationResult, 1)}
	s.socketBatchMu.Lock()
	if s.socketBatchSlots == nil {
		s.socketBatchSlots = make(chan struct{}, socketAuthorizationBatchConcurrency)
	}
	pending := &s.socketPending
	if touch {
		pending = &s.sessionTouchPending
	}
	b := *pending
	if b == nil {
		batchCtx, cancel := context.WithCancel(context.Background())
		b = &socketAuthorizationBatch{ctx: batchCtx, cancel: cancel, slots: s.socketBatchSlots, touch: touch}
		*pending = b
		b.timer = time.AfterFunc(socketAuthorizationBatchWait, func() { s.startSocketBatch(b) })
	}
	b.requests = append(b.requests, r)
	b.active++
	full := len(b.requests) == socketAuthorizationBatchSize
	if full {
		b.started = true
		*pending = nil
		b.timer.Stop()
	}
	s.socketBatchMu.Unlock()
	if full {
		go s.executeSocketBatch(b)
	}
	defer func() {
		s.socketBatchMu.Lock()
		b.active--
		last := b.active == 0
		if last && !b.started {
			// Do not append a later live request to an already cancelled batch.
			b.started = true
			if *pending == b {
				*pending = nil
			}
			b.timer.Stop()
		}
		s.socketBatchMu.Unlock()
		if last {
			// One cancelled client cannot cancel other recipients. When all
			// callers leave, cancel an in-flight/queued DB read as well.
			b.cancel()
		}
	}()
	select {
	case <-ctx.Done():
		return SocketAuthorization{}, ctx.Err()
	case result := <-r.result:
		if err := ctx.Err(); err != nil {
			return SocketAuthorization{}, err
		}
		return result.value, result.err
	}
}

func (s *Service) startSocketBatch(b *socketAuthorizationBatch) {
	s.socketBatchMu.Lock()
	if b.started {
		s.socketBatchMu.Unlock()
		return
	}
	b.started = true
	pending := &s.socketPending
	if b.touch {
		pending = &s.sessionTouchPending
	}
	if *pending == b {
		*pending = nil
	}
	s.socketBatchMu.Unlock()
	s.executeSocketBatch(b)
}

func (s *Service) executeSocketBatch(b *socketAuthorizationBatch) {
	results := make([]socketAuthorizationResult, len(b.requests))
	if !b.touch {
		for i := range results {
			results[i].err = sql.ErrNoRows
		}
	}
	err := s.querySocketBatch(b, results)
	for i, r := range b.requests {
		if err != nil {
			r.result <- socketAuthorizationResult{err: err}
		} else {
			r.result <- results[i]
		}
	}
}

func (s *Service) querySocketBatch(b *socketAuthorizationBatch, results []socketAuthorizationResult) error {
	select {
	case b.slots <- struct{}{}:
		defer func() { <-b.slots }()
	case <-b.ctx.Done():
		return b.ctx.Err()
	}
	if err := b.ctx.Err(); err != nil {
		return err
	}
	if b.touch {
		return s.querySessionTouches(b)
	}
	type input struct {
		Index   int    `json:"i"`
		Token   string `json:"token"`
		Channel string `json:"channel"`
		Scope   string `json:"scope"`
	}
	inputs := make([]input, len(b.requests))
	for i, r := range b.requests {
		inputs[i] = input{i, r.token, r.channel, r.scope}
	}
	raw, err := json.Marshal(inputs)
	if err != nil {
		return err
	}
	s.socketReadMu.Lock()
	if s.socketBatchRead == nil {
		// LIMIT 1 keeps the unique-token lookup parameterized per input rather
		// than building a large join over the whole user directory.
		q := socketAuthorizationBatchSQL()
		stmt, e := s.db.PrepareContext(b.ctx, q)
		if e != nil {
			s.socketReadMu.Unlock()
			return e
		}
		s.socketBatchRead = stmt
	}
	stmt := s.socketBatchRead
	s.socketReadMu.Unlock()
	rows, err := stmt.QueryContext(b.ctx, raw, time.Now().UnixMilli())
	if err != nil {
		return err
	}
	defer rows.Close()
	seen := make([]bool, len(results))
	// Scan targets escape through database/sql. Reuse one target per batch;
	// assigning the value below copies all headers (there are no slices/maps).
	var a SocketAuthorization
	var i int
	for rows.Next() {
		i = 0
		a = SocketAuthorization{}
		if err = rows.Scan(&i, &a.SessionID, &a.UserID, &a.TenantID, &a.DomainID, &a.LastActivityAt, &a.ExpiresAt,
			&a.Policies[0], &a.Policies[1], &a.Policies[2], &a.Channel.ID, &a.Channel.TenantID,
			&a.Channel.Name, &a.Channel.DisplayName, &a.Channel.Kind); err != nil {
			return err
		}
		if i < 0 || i >= len(results) || seen[i] {
			return fmt.Errorf("invalid socket authorization result correlation")
		}
		seen[i] = true
		results[i] = socketAuthorizationResult{value: a}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	return rows.Close()
}

// Policies are looked up once per distinct authorized scope, in the same fresh
// SQL statement/snapshot as all recipient checks. Materialization prevents the
// planner from repeating correlated settings lookups for every recipient.
// Tokens, users, channel membership, labels and expiry are still checked per row;
// no policy or authorization is retained between requests/batches/events.
func socketAuthorizationBatchSQL() string {
	return `WITH requested AS (
 SELECT * FROM json_to_recordset($1::json) AS r(i int,token text,channel text,scope text)
 ), authorized(i,session_id,user_id,tenant_id,domain_id,last_activity_at,expires_at,
 channel_id,channel_tenant_id,channel_name,channel_display_name,channel_kind) AS MATERIALIZED (
 SELECT requested.i,checked.* FROM requested
 CROSS JOIN LATERAL (` + socketAuthorizationProjection("requested.channel", "requested.scope", "requested.token", "$2", "") + ` LIMIT 1) checked
 ), policies(tenant_id,domain_id,server_policy,tenant_policy,domain_policy) AS MATERIALIZED (
 SELECT scopes.tenant_id,scopes.domain_id,` + socketPolicySQL("scopes.tenant_id", "scopes.domain_id") + `
 FROM (SELECT DISTINCT tenant_id,domain_id FROM authorized) scopes
 )
 SELECT a.i,a.session_id,a.user_id,a.tenant_id,a.domain_id,a.last_activity_at,a.expires_at,
 p.server_policy,p.tenant_policy,p.domain_policy,
 a.channel_id,a.channel_tenant_id,a.channel_name,a.channel_display_name,a.channel_kind
 FROM authorized a JOIN policies p ON p.tenant_id=a.tenant_id AND p.domain_id=a.domain_id`
}

// Leave database connections available to socket authorization and control
// queries. REST waits before starting its DB work instead of filling the pool.
// This is an admission limit, not another pool or additional connections.
func (s *Service) ConcurrentRESTLimit() int {
	if !s.postgres || s.db == nil {
		return 0
	}
	max := s.db.Stats().MaxOpenConnections
	if max < 8 {
		return 0
	}
	// One pool connection belongs to the storage maintenance lease.
	n := max - socketAuthorizationBatchConcurrency - 1
	if n < 1 {
		return 0
	}
	if n > 16 {
		n = 16
	}
	return n
}
