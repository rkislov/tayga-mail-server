package storage

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
)

// FlowSyncStateVersionReader supports metadata-only checks and an atomic,
// validated payload/version read. The metadata-only method does not fetch
// blobs, decode gzip/JSON or refresh EWS activity. An empty version disables
// the fast path.
type FlowSyncStateVersionReader interface {
	FlowSyncStateVersion(context.Context, string, string, string) (string, error)
	FlowSyncStateWithVersion(context.Context, string, string, string) (raw, version string, err error)
}

func (s *Store) FlowSyncStateVersion(ctx context.Context, user, client, collection string) (string, error) {
	var generation string
	var version int64
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT state_generation,state_version FROM flowsync_states WHERE user_id=? AND client_id=? AND collection_id=?`), user, client, collection).Scan(&generation, &version)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if generation == "" || version < 0 {
		return "", nil
	}
	return generation + ":" + strconv.FormatInt(version, 10), nil
}

// The payload and version come from one MVCC SELECT. A separate version read
// after decoding could otherwise attach a newer Sync's version to an old ACK.
func (s *Store) FlowSyncStateWithVersion(ctx context.Context, user, client, collection string) (string, string, error) {
	var saved storedSyncState
	var generation string
	var version int64
	targets := append(saved.targets(), &generation, &version)
	err := s.db.QueryRowContext(ctx, s.rebind("SELECT "+syncStateColumns+",s.state_generation,s.state_version"+syncStateFrom+" WHERE s.user_id=? AND s.client_id=? AND s.collection_id=?"), user, client, collection).Scan(targets...)
	if err == sql.ErrNoRows {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	raw, err := saved.decode(user, collection)
	if err != nil {
		return "", "", err
	}
	if strings.HasPrefix(client, "ews:") {
		s.touchSyncStateActivity(ctx, user, client, collection)
	}
	token := ""
	if generation != "" && version >= 0 {
		token = generation + ":" + strconv.FormatInt(version, 10)
	}
	return raw, token, nil
}
