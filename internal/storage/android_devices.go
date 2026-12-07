package storage

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type AndroidDevice struct {
	ID              string `json:"id"`
	UserID          string `json:"user_id"`
	Label           string `json:"label"`
	Status          string `json:"status"`
	CreatedAt       int64  `json:"created_at"`
	InviteExpiresAt int64  `json:"invite_expires_at"`
	LastSeen        int64  `json:"last_seen"`
	OSVersion       string `json:"os_version"`
	AppVersion      string `json:"app_version"`
	Model           string `json:"model"`
	UpdatedBy       string `json:"updated_by"`
	AndroidPolicy
}

type AndroidPolicy struct {
	IdleSeconds     int  `json:"idle_seconds"`
	AllowCamera     bool `json:"allow_camera"`
	AllowMicrophone bool `json:"allow_microphone"`
}

type AndroidDeviceInfo struct {
	OSVersion  string `json:"os_version"`
	AppVersion string `json:"app_version"`
	Model      string `json:"model"`
}

const androidDeviceFields = `id,user_id,label,status,created_at,invite_expires_at,last_seen,
	os_version,app_version,model,idle_seconds,allow_camera,allow_microphone,updated_by`

func scanAndroidDevice(row interface{ Scan(...any) error }) (*AndroidDevice, error) {
	d := &AndroidDevice{}
	err := row.Scan(&d.ID, &d.UserID, &d.Label, &d.Status, &d.CreatedAt, &d.InviteExpiresAt,
		&d.LastSeen, &d.OSVersion, &d.AppVersion, &d.Model, &d.IdleSeconds, &d.AllowCamera, &d.AllowMicrophone, &d.UpdatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return d, err
}

func (s *Store) CreateAndroidInvite(ctx context.Context, d AndroidDevice, invite string) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO android_devices
		(id,user_id,label,status,created_at,invite_expires_at,invite_hash,updated_by)
		VALUES (?,?,?,'invited',?,?,?,?)`), d.ID, d.UserID, d.Label, d.CreatedAt,
		d.InviteExpiresAt, authStateHash(invite), d.UpdatedBy)
	return err
}

func (s *Store) EnrollAndroidDevice(ctx context.Context, invite, credential string, info AndroidDeviceInfo) error {
	now := time.Now().Unix()
	result, err := s.db.ExecContext(ctx, s.rebind(`UPDATE android_devices
		SET status='active', invite_hash=NULL, credential_hash=?, last_seen=?, os_version=?, app_version=?, model=?
		WHERE invite_hash=? AND status='invited' AND invite_expires_at>?
		AND EXISTS (SELECT 1 FROM users WHERE users.id=android_devices.user_id AND users.enabled=?)`),
		authStateHash(credential), now, info.OSVersion, info.AppVersion, info.Model, authStateHash(invite), now, true)
	return requireAuthRow(result, err)
}

func (s *Store) AndroidDeviceByCredential(ctx context.Context, credential string) (*AndroidDevice, error) {
	return scanAndroidDevice(s.db.QueryRowContext(ctx, s.rebind(`SELECT `+androidDeviceFields+
		` FROM android_devices WHERE credential_hash=?`), authStateHash(credential)))
}

func (s *Store) GetAndroidDevice(ctx context.Context, id string) (*AndroidDevice, error) {
	return scanAndroidDevice(s.db.QueryRowContext(ctx, s.rebind(`SELECT `+androidDeviceFields+
		` FROM android_devices WHERE id=?`), id))
}

func (s *Store) ListAndroidDevices(ctx context.Context) ([]*AndroidDevice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+androidDeviceFields+` FROM android_devices ORDER BY created_at DESC,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*AndroidDevice
	for rows.Next() {
		d, err := scanAndroidDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) CheckInAndroidDevice(ctx context.Context, credential string, info AndroidDeviceInfo) (*AndroidDevice, error) {
	return scanAndroidDevice(s.db.QueryRowContext(ctx, s.rebind(`UPDATE android_devices
		SET last_seen=?, os_version=?, app_version=?, model=?,
		status=CASE WHEN status='wipe_pending' THEN 'wipe_sent' ELSE status END
		WHERE credential_hash=? RETURNING `+androidDeviceFields), time.Now().Unix(),
		info.OSVersion, info.AppVersion, info.Model, authStateHash(credential)))
}

func (s *Store) ChangeAndroidDevice(ctx context.Context, d *AndroidDevice, status, actor string, policy AndroidPolicy) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, s.rebind(`UPDATE android_devices
		SET status=?, updated_by=?, idle_seconds=?, allow_camera=?, allow_microphone=?,
		invite_hash=CASE WHEN ?='revoked' THEN NULL ELSE invite_hash END
		WHERE id=? AND status=? AND idle_seconds=? AND allow_camera=? AND allow_microphone=?`),
		status, actor, policy.IdleSeconds, policy.AllowCamera, policy.AllowMicrophone, status,
		d.ID, d.Status, d.IdleSeconds, d.AllowCamera, d.AllowMicrophone)
	if err := requireAuthRow(result, err); err != nil {
		return err
	}
	if status == "wipe_pending" || status == "revoked" {
		if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM oauth_tokens WHERE android_device_id=?`), d.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) DeleteAndroidTokens(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM oauth_tokens WHERE android_device_id=?`), id)
	return err
}
