package storage

import (
	"context"
	"database/sql"
	"strings"
)

// CalendarAttachmentMetadata contains the fields used by sync change detection.
// Stored EWS item bodies and blob paths are not prefetched.
type CalendarAttachmentMetadata struct {
	ID, Filename, ContentType string
	Size                      int64
}

// CalendarAttachmentBatch is request-local metadata for an owned event.
// Invitation copies keep the individual shared-file and signed-link checks.
// This is not a download authorization result; downloads always revalidate.
type CalendarAttachmentBatch struct {
	Files      []CalendarAttachmentMetadata
	Individual bool
}

type CalendarAttachmentBatchReader interface {
	ReadCalendarAttachmentBatch(context.Context, string, []string, bool) (map[string]CalendarAttachmentBatch, error)
}

// ReadCalendarAttachmentBatch batches the common case of owned events without
// an active invitation. Only those events' local files can be used directly.
// A missing map key denotes a missing/unowned object, never an empty event.
func (s *Store) ReadCalendarAttachmentBatch(ctx context.Context, userID string, ids []string, includeFiles bool) (map[string]CalendarAttachmentBatch, error) {
	result := make(map[string]CalendarAttachmentBatch, len(ids))
	unique := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	if len(unique) == 0 {
		return result, ctx.Err()
	}
	var options *sql.TxOptions
	if s.dialect == DialectPostgres {
		options = &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	}
	tx, err := s.db.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for start := 0; start < len(unique); start += 500 {
		part := unique[start:min(start+500, len(unique))]
		args := make([]any, 0, len(part)+1)
		args = append(args, userID)
		for _, id := range part {
			args = append(args, id)
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")
		rows, err := tx.QueryContext(ctx, s.rebind(`SELECT o.id, COUNT(i.id)>0
 FROM calendar_objects o JOIN calendars c ON c.id=o.calendar_id
 LEFT JOIN calendar_invites i ON i.calendar_object_id=o.id
  AND i.attendee_user_id=c.user_id AND i.event_uid=o.uid
  AND i.partstat IN ('NEEDS-ACTION','ACCEPTED','TENTATIVE')
 WHERE c.user_id=? AND o.id IN (`+placeholders+`) GROUP BY o.id`), args...)
		if err != nil {
			return nil, err
		}
		var local []string
		for rows.Next() {
			var id string
			var individual bool
			if err = rows.Scan(&id, &individual); err != nil {
				rows.Close()
				return nil, err
			}
			result[id] = CalendarAttachmentBatch{Individual: individual}
			if !individual {
				local = append(local, id)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		if !includeFiles || len(local) == 0 {
			continue
		}
		args = make([]any, len(local))
		for i, id := range local {
			args[i] = id
		}
		rows, err = tx.QueryContext(ctx, s.rebind(`SELECT calendar_object_id, id, filename, content_type, size FROM calendar_attachments WHERE calendar_object_id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(local)), ",")+`) ORDER BY created_at, filename`), args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var objectID string
			var file CalendarAttachmentMetadata
			err := rows.Scan(&objectID, &file.ID, &file.Filename, &file.ContentType, &file.Size)
			if err != nil {
				rows.Close()
				return nil, err
			}
			value := result[objectID]
			value.Files = append(value.Files, file)
			result[objectID] = value
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}
