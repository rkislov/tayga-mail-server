package mattermost

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/mmsettings"
	"github.com/tayga/tms/internal/storage"
)

// Called for every delivery, heartbeat and client action. There is no TTL or
// cross-event cache: revocation, user/scope changes and policy edits are read
// anew. Initial authentication still registers only live OAuth credentials.
func (s *API) socketDelivery(ctx context.Context, token, channel string) (*storage.User, chat.Channel, error) {
	return s.socketDeliveryInto(ctx, token, channel, nil)
}

// A socket may reuse its own scratch user after the previous send completes.
// Reader and event goroutines must use separate scratch values. Legacy adapters
// still return their full authenticated User; nothing is cached across checks.
func (s *API) socketDeliveryInto(ctx context.Context, token, channel string, dst *storage.User) (*storage.User, chat.Channel, error) {
	if token == "" {
		return nil, chat.Channel{}, chat.ErrForbidden
	}
	store, native := s.store.(*storage.Store)
	policyStore, nativePolicy := s.policy.Store.(*storage.Store)
	if strings.HasPrefix(token, "tmsbot_") || !native || !nativePolicy || store != policyStore {
		return s.legacySocketDelivery(ctx, token, channel)
	}
	a, err := s.chat.ReadSocketAuthorization(ctx, token, channel)
	if errors.Is(err, sql.ErrNoRows) {
		// Match authenticate: a live OAuth credential may recreate a missing
		// adapter session. Expired unregistered credentials remain rejected.
		return s.legacySocketDelivery(ctx, token, channel)
	}
	if err != nil {
		return nil, chat.Channel{}, err
	}
	enabled := s.policy.Defaults.Enabled
	for _, raw := range a.Policies {
		if !raw.Valid {
			continue
		}
		var override mmsettings.Overrides
		// Validate the full stored override exactly as Resolve does, including
		// malformed fields unrelated to Enabled. Avoid building plugin models.
		if err := json.Unmarshal([]byte(raw.String), &override); err != nil {
			return nil, chat.Channel{}, err
		}
		if override.Enabled != nil {
			enabled = *override.Enabled
		}
	}
	if !enabled {
		return nil, chat.Channel{}, chat.ErrForbidden
	}
	now := time.Now().UnixMilli()
	if a.ExpiresAt <= now {
		return nil, chat.Channel{}, chat.ErrForbidden
	}
	if a.LastActivityAt < now-60000 {
		if err := s.chat.TouchSession(ctx, a.SessionID, now); err != nil {
			return nil, chat.Channel{}, err
		}
		if a.ExpiresAt <= time.Now().UnixMilli() {
			return nil, chat.Channel{}, chat.ErrForbidden
		}
	}
	if dst == nil {
		dst = new(storage.User)
	}
	*dst = storage.User{ID: a.UserID, TenantID: a.TenantID, DomainID: a.DomainID, Enabled: true}
	return dst, a.Channel, nil
}

func (s *API) legacySocketDelivery(ctx context.Context, token, channel string) (*storage.User, chat.Channel, error) {

	u, err := s.authenticate(ctx, token)
	if err != nil {
		return nil, chat.Channel{}, err
	}
	policy, err := s.policy.Resolve(ctx, userScope(u))
	if err != nil {
		return nil, chat.Channel{}, err
	}
	if !policy.Enabled {
		return nil, chat.Channel{}, chat.ErrForbidden
	}
	if channel == "" {
		return u, chat.Channel{}, nil
	}
	c, err := s.chat.DeliveryChannel(ctx, u.TenantID, u.ID, channel)
	// A missing channel must suppress the event, not invalidate the session.
	if err != nil {
		return u, chat.Channel{}, nil
	}
	return u, c, nil

}
