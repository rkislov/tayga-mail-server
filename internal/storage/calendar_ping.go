package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
)

// CalendarPingRevisionReader provides committed invalidation tokens, never
// authorization to skip a Sync. Missing/unsupported tokens use the full path.
type CalendarPingRevisionReader interface {
	CalendarPingRevision(context.Context, string, string) (string, error)
}

func (s *Store) CalendarPingRevision(ctx context.Context, userID, calendarID string) (string, error) {
	collation := "BINARY"
	if s.dialect == DialectPostgres {
		collation = `"C"`
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(`WITH owned AS (
 SELECT id,user_id FROM calendars WHERE user_id=? AND id=?
 ), invitations AS (
 SELECT i.id,i.organizer_user_id,i.event_uid FROM calendar_invites i
 JOIN calendar_objects dst ON dst.id=i.calendar_object_id
 JOIN owned c ON c.id=dst.calendar_id
 ), keys AS (
 SELECT 'calendar:' || id AS key FROM owned
 UNION SELECT 'user:' || user_id FROM owned
 UNION SELECT 'graph:' || user_id FROM owned
 UNION SELECT 'invite:' || id FROM invitations
 UNION SELECT 'user:' || organizer_user_id FROM invitations
 UNION SELECT 'graph:' || organizer_user_id FROM invitations
 UNION SELECT 'calendar:' || src.calendar_id FROM invitations i
 JOIN calendars sender ON sender.user_id=i.organizer_user_id
 JOIN calendar_objects src ON src.calendar_id=sender.id AND src.uid=i.event_uid
 ) SELECT k.key,r.generation,r.revision FROM keys k
 LEFT JOIN calendar_ping_revisions r ON r.id=k.key ORDER BY k.key COLLATE `+collation), userID, calendarID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	hash := sha256.New()
	configuration := sha256.Sum256(append(append([]byte(s.calendarLinkBase), 0), s.calendarLinkKey...))
	hash.Write(configuration[:])
	count := 0
	complete := true
	for rows.Next() {
		var key string
		var generation sql.NullString
		var revision sql.NullInt64
		if err = rows.Scan(&key, &generation, &revision); err != nil {
			return "", err
		}
		count++
		if !generation.Valid || !revision.Valid {
			complete = false
			continue
		}
		var frame [8]byte
		for _, value := range []string{key, generation.String} {
			binary.BigEndian.PutUint64(frame[:], uint64(len(value)))
			hash.Write(frame[:])
			hash.Write([]byte(value))
		}
		binary.BigEndian.PutUint64(frame[:], uint64(revision.Int64))
		hash.Write(frame[:])
	}
	if err = rows.Err(); err != nil {
		return "", err
	}
	if count == 0 {
		return "", ErrNotFound
	}
	if !complete {
		return "", nil
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
