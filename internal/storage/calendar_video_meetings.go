package storage

import (
	"context"
	"database/sql"
	"time"
)

type CalendarVideoMeeting struct {
	EventID, Room, OrganizerID string
	CreatedAt                  time.Time
	GuestTokenHash             string
}

func (s *Store) createCalendarVideoMeeting(ctx context.Context, tx *sql.Tx, event *CalendarObject) error {
	video := event.VideoMeeting
	_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO calendar_video_meetings (event_id,room,organizer_user_id,created_at,guest_token_hash)
		VALUES (?,?,?,?,?)`), event.ID, video.Room, video.OrganizerID, time.Now().UTC(), video.GuestTokenHash)
	return mapErr(err)
}

func (s *Store) updateCalendarVideoGuests(ctx context.Context, tx *sql.Tx, event *CalendarObject) error {
	video := event.VideoMeeting
	result, err := tx.ExecContext(ctx, s.rebind(`UPDATE calendar_video_meetings SET guest_token_hash=?
		WHERE event_id=? AND room=? AND organizer_user_id=?`), video.GuestTokenHash, event.ID, video.Room, video.OrganizerID)
	if err != nil {
		return mapErr(err)
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return ErrCalendarConflict
	}
	return err
}

func (s *Store) GetCalendarVideoMeeting(ctx context.Context, room string) (CalendarVideoMeeting, error) {
	var meeting CalendarVideoMeeting
	err := s.db.QueryRowContext(ctx, s.rebind(`SELECT event_id,room,organizer_user_id,created_at,guest_token_hash
		FROM calendar_video_meetings WHERE room=?`), room).Scan(&meeting.EventID, &meeting.Room, &meeting.OrganizerID, &meeting.CreatedAt, &meeting.GuestTokenHash)
	return meeting, mapErr(err)
}

func (s *Store) ListCalendarVideoMeetings(ctx context.Context, user *User) ([]CalendarVideoMeeting, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT m.event_id,m.room,m.organizer_user_id,m.created_at
		FROM calendar_video_meetings m JOIN calendar_objects c ON c.id=m.event_id
		JOIN users o ON o.id=m.organizer_user_id
		WHERE o.enabled AND o.tenant_id=? AND o.domain_id=? AND (o.id=? OR EXISTS (
			SELECT 1 FROM calendar_invites i WHERE i.organizer_user_id=o.id AND i.event_uid=c.uid AND i.attendee_user_id=?
		)) ORDER BY m.created_at DESC`), user.TenantID, user.DomainID, user.ID, user.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var meetings []CalendarVideoMeeting
	for rows.Next() {
		var m CalendarVideoMeeting
		if err := rows.Scan(&m.EventID, &m.Room, &m.OrganizerID, &m.CreatedAt); err != nil {
			return nil, err
		}
		meetings = append(meetings, m)
	}
	return meetings, rows.Err()
}
