package chat

import (
	"context"
	"database/sql"
	"errors"

	"github.com/tayga/tms/internal/storage"
	"strings"
	"time"
	"unicode/utf8"
)

// SocketAuthorization is a fresh database view, never a cached authorization.
// Policies are nullable: a missing setting differs from malformed empty JSON.
type SocketAuthorization struct {
	SessionID, UserID, TenantID, DomainID string
	LastActivityAt, ExpiresAt             int64
	Policies                              [3]sql.NullString
	Channel                               Channel
}

// Arguments are SQL expressions owned by this package, never client input.
func socketAuthorizationSQL(channel, scope, token, now string) string {
	return socketAuthorizationProjection(channel, scope, token, now, socketPolicySQL("u.tenant_id", "u.domain_id")+",")
}

func socketPolicySQL(tenant, domain string) string {
	return `(SELECT value FROM settings WHERE key='mattermost.policy:server'),
 (SELECT value FROM settings WHERE key='mattermost.policy:tenant:'||` + tenant + `),
 (SELECT value FROM settings WHERE key='mattermost.policy:domain:'||` + tenant + `||':'||` + domain + `)`
}

func socketAuthorizationProjection(channel, scope, token, now, policies string) string {
	return `SELECT cs.session_id,u.id,u.tenant_id,u.domain_id,cs.last_activity_at,cs.expires_at,
` + policies + `
 COALESCE(c.id,''),COALESCE(c.tenant_id,''),
 COALESCE(c.name,''),COALESCE(c.display_name,''),COALESCE(c.kind,'')
 FROM oauth_tokens t
 JOIN chat_sessions cs ON cs.session_id=t.id
 JOIN users u ON u.id=t.user_id AND u.enabled AND u.tenant_id=cs.tenant_id AND u.domain_id=cs.domain_id
 JOIN tenants tenant ON tenant.id=u.tenant_id
 JOIN domains domain ON domain.id=u.domain_id AND domain.tenant_id=u.tenant_id
 LEFT JOIN chat_members m ON m.user_id=u.id AND m.channel_id=` + channel + `
 LEFT JOIN chat_channels c ON c.id=m.channel_id AND c.tenant_id=u.tenant_id` + strings.ReplaceAll(channelDomainPredicate, "?", scope) + `
 WHERE t.access_token=` + token + ` AND cs.expires_at>` + now
}

// ReadSocketAuthorization reads the registered adapter session, current user,
// policy scopes and membership in one statement. It deliberately omits channel
// message counters: delivery needs identity, access and channel labels only.
func (s *Service) ReadSocketAuthorization(ctx context.Context, token, channelID string) (SocketAuthorization, error) {
	if s.postgres && batchableSocketInputs(token, channelID, DomainScope(ctx)) {
		return s.readSocketAuthorizationBatch(ctx, token, channelID)
	}
	var a SocketAuthorization
	q := socketAuthorizationSQL("?", "?", "?", "?")
	// Reuse SQL binding and the prepared plan across recipients. A transient
	// first-call error is not cached; the next delivery may retry preparation.
	s.socketReadMu.Lock()
	if s.socketRead == nil {
		stmt, err := s.db.PrepareContext(ctx, s.q(q))
		if err != nil {
			s.socketReadMu.Unlock()
			return a, err
		}
		s.socketRead = stmt
	}
	stmt := s.socketRead
	s.socketReadMu.Unlock()
	err := stmt.QueryRowContext(ctx, channelID, DomainScope(ctx), DomainScope(ctx), token, time.Now().UnixMilli()).Scan(
		&a.SessionID, &a.UserID, &a.TenantID, &a.DomainID, &a.LastActivityAt, &a.ExpiresAt,
		&a.Policies[0], &a.Policies[1], &a.Policies[2], &a.Channel.ID, &a.Channel.TenantID,
		&a.Channel.Name, &a.Channel.DisplayName, &a.Channel.Kind)
	return a, err
}

// DeliveryChannel preserves the normal membership/domain gate for credentials
// (such as external bots) that use the legacy authentication path.
func (s *Service) DeliveryChannel(ctx context.Context, uTenant, uID, id string) (Channel, error) {
	var c Channel
	err := s.db.QueryRowContext(ctx, s.q(`SELECT c.id,c.tenant_id,c.name,c.display_name,c.kind
 FROM chat_channels c JOIN chat_members m ON m.channel_id=c.id
 WHERE c.id=? AND c.tenant_id=? AND m.user_id=?`+channelDomainPredicate), id, uTenant, uID, DomainScope(ctx), DomainScope(ctx)).Scan(&c.ID, &c.TenantID, &c.Name, &c.DisplayName, &c.Kind)
	if errors.Is(err, sql.ErrNoRows) {
		err = storage.ErrNotFound
	}
	return c, err
}

// JSON parameters must never normalize invalid credential bytes or let a NUL
// in one request abort the shared PostgreSQL statement for other callers.
func batchableSocketInputs(values ...string) bool {
	size := 0
	for _, v := range values {
		size += len(v)
		if size > 4096 || !utf8.ValidString(v) || strings.IndexByte(v, 0) >= 0 {
			return false
		}
	}
	return true
}
