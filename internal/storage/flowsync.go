package storage

import (
	"context"
	"database/sql"
	"time"
)

// FlowSyncDevice is a mobile/desktop client registered with FlowSync.
type FlowSyncDevice struct {
	RetiredAt   *time.Time
	Address     string
	Agent       string
	Version     string
	Provisioned bool
	Blocked     bool
	WipeStatus  string
	ID          string
	UserID      string
	DeviceID    string
	DeviceType  string
	PolicyKey   string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// FlowSyncSyncKey tracks per-collection sync state for a device.
type FlowSyncSyncKey struct {
	ID           string
	DeviceRowID  string
	CollectionID string
	SyncKey      string
	UpdatedAt    time.Time
}

func (s *Store) EnsureFlowSyncDevice(ctx context.Context, userID, deviceID, deviceType string) (*FlowSyncDevice, error) {
	q := s.rebind(`SELECT id, user_id, device_id, device_type, policy_key, created_at, updated_at, address, agent, version, provisioned, blocked, wipe_status, retired_at
		FROM flowsync_devices WHERE user_id = ? AND device_id = ?`)
	d := &FlowSyncDevice{}
	err := s.db.QueryRowContext(ctx, q, userID, deviceID).Scan(
		&d.ID, &d.UserID, &d.DeviceID, &d.DeviceType, &d.PolicyKey, &d.CreatedAt, &d.UpdatedAt, &d.Address, &d.Agent, &d.Version, &d.Provisioned, &d.Blocked, &d.WipeStatus, &d.RetiredAt,
	)
	if err == nil {
		if deviceType != "" && d.DeviceType != deviceType {
			_ = s.UpdateFlowSyncDeviceType(ctx, d.ID, deviceType)
			d.DeviceType = deviceType
		}
		return d, nil
	}
	if err != sql.ErrNoRows {
		return nil, err
	}
	now := time.Now().UTC()
	d = &FlowSyncDevice{
		ID:         NewID(),
		UserID:     userID,
		DeviceID:   deviceID,
		DeviceType: deviceType,
		PolicyKey:  "0",
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	ins := s.rebind(`INSERT INTO flowsync_devices (id, user_id, device_id, device_type, policy_key, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT (user_id, device_id) DO NOTHING`)
	result, err := s.db.ExecContext(ctx, ins, d.ID, d.UserID, d.DeviceID, d.DeviceType, d.PolicyKey, now, now)
	if err != nil {
		return nil, err
	}
	if n, err := result.RowsAffected(); err == nil && n == 0 {
		return s.EnsureFlowSyncDevice(ctx, userID, deviceID, deviceType)
	}
	return d, nil
}

func (s *Store) UpdateFlowSyncDeviceType(ctx context.Context, id, deviceType string) error {
	q := s.rebind(`UPDATE flowsync_devices SET device_type = ?, updated_at = ? WHERE id = ?`)
	_, err := s.db.ExecContext(ctx, q, deviceType, time.Now().UTC(), id)
	return err
}

func (s *Store) SetFlowSyncPolicyKey(ctx context.Context, deviceRowID, policyKey string) error {
	q := s.rebind(`UPDATE flowsync_devices SET policy_key = ?, updated_at = ? WHERE id = ?`)
	_, err := s.db.ExecContext(ctx, q, policyKey, time.Now().UTC(), deviceRowID)
	return err
}

func (s *Store) GetFlowSyncSyncKey(ctx context.Context, deviceRowID, collectionID string) (string, error) {
	q := s.rebind(`SELECT sync_key FROM flowsync_synckeys WHERE device_row_id = ? AND collection_id = ?`)
	var key string
	err := s.db.QueryRowContext(ctx, q, deviceRowID, collectionID).Scan(&key)
	if err == sql.ErrNoRows {
		return "0", nil
	}
	return key, err
}

func (s *Store) SetFlowSyncSyncKey(ctx context.Context, deviceRowID, collectionID, syncKey string) error {
	q := s.rebind(`INSERT INTO flowsync_synckeys (id, device_row_id, collection_id, sync_key, updated_at)
 VALUES (?, ?, ?, ?, ?) ON CONFLICT (device_row_id, collection_id) DO UPDATE SET sync_key = excluded.sync_key, updated_at = excluded.updated_at`)
	_, err := s.db.ExecContext(ctx, q, NewID(), deviceRowID, collectionID, syncKey, time.Now().UTC())
	return err
}

func (s *Store) ListFlowSyncDevices(ctx context.Context) ([]*FlowSyncDevice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,user_id,device_id,device_type,policy_key,created_at,updated_at,address,agent,version,provisioned,blocked,wipe_status,retired_at FROM flowsync_devices ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*FlowSyncDevice{}
	for rows.Next() {
		d := &FlowSyncDevice{}
		if err = rows.Scan(&d.ID, &d.UserID, &d.DeviceID, &d.DeviceType, &d.PolicyKey, &d.CreatedAt, &d.UpdatedAt, &d.Address, &d.Agent, &d.Version, &d.Provisioned, &d.Blocked, &d.WipeStatus, &d.RetiredAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
func (s *Store) TouchFlowSyncDevice(ctx context.Context, id, address, agent, version string, provisioned bool) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`UPDATE flowsync_devices SET address=?,agent=?,version=?,provisioned=CASE WHEN ? THEN ? ELSE provisioned END,updated_at=? WHERE id=?`), address, agent, version, provisioned, true, time.Now().UTC(), id)
	return err
}
func (s *Store) SetFlowSyncDeviceControl(ctx context.Context, id string, blocked bool, wipe string) error {
	result, err := s.db.ExecContext(ctx, s.rebind(`UPDATE flowsync_devices SET blocked=?,wipe_status=? WHERE id=? AND retired_at IS NULL`), blocked, wipe, id)
	if err == nil {
		n, e := result.RowsAffected()
		if e != nil {
			return e
		}
		if n == 0 {
			return ErrUnauthorized
		}
	}
	return err
}

// State is scoped to an authenticated user and client, including replay data.
func (s *Store) GetFlowSyncState(ctx context.Context, userID, clientID, collectionID string) (string, error) {
	return s.readCompactSyncState(ctx, userID, clientID, collectionID, true)
}
func (s *Store) PutFlowSyncState(ctx context.Context, userID, clientID, collectionID, state string) error {
	_, err := s.putCompactSyncState(ctx, userID, clientID, collectionID, state, time.Now().UTC(), false)
	return err
}

// FlowSyncOverview contains no device policy keys, client-provided identifiers
// or subscription contents. The device reference is a server-generated row ID.
type FlowSyncOverview struct {
	EWSSubscriptions int                     `json:"ews_subscriptions"`
	Devices          []FlowSyncDeviceSummary `json:"devices"`
}
type FlowSyncDeviceSummary struct {
	ID       string    `json:"id"`
	LastSeen time.Time `json:"last_seen"`
	Blocked  bool      `json:"blocked"`
}

func (s *Store) FlowSyncOverview(ctx context.Context, userID string) (FlowSyncOverview, error) {
	out := FlowSyncOverview{Devices: []FlowSyncDeviceSummary{}}
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT count(*) FROM ews_streams WHERE user_id=? AND version>=0 AND expires_at>?`), userID, time.Now().Unix()).Scan(&out.EWSSubscriptions)
	if err != nil {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT id,updated_at,blocked FROM flowsync_devices WHERE user_id=? AND retired_at IS NULL ORDER BY updated_at DESC LIMIT 50`), userID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var device FlowSyncDeviceSummary
		if err = rows.Scan(&device.ID, &device.LastSeen, &device.Blocked); err != nil {
			return out, err
		}
		out.Devices = append(out.Devices, device)
	}
	return out, rows.Err()
}
