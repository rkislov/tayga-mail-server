// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/tayga/tms/internal/calutil"
)

// A CalDAV client can save a received event before its email reaches us.
// Only link a pending invitation on the attendee's own calendar. The PUT
// itself neither sends a reply nor dispatches invitations to the roster.
func (s *Store) linkCalDAVInvitationTx(ctx context.Context, tx *sql.Tx, userID string, o *CalendarObject) error {
	m := calutil.CalDAVInvitation(o.Data)
	if m == nil || m.UID != o.UID {
		return nil
	}
	var owner string
	if err := tx.QueryRowContext(ctx, s.rebind("SELECT user_id FROM calendars WHERE id=?"), o.CalendarID).Scan(&owner); err != nil {
		return err
	}
	if owner != userID {
		return nil
	}
	org := strings.ToLower(m.Organizer.Email)
	if local, err := s.calendarRecipientTx(ctx, tx, org); err != nil || local != "" {
		return err
	}
	addr, err := s.externalAttendee(ctx, tx, userID, m)
	if err != nil || addr == "" {
		return err
	}
	var pending bool
	for _, a := range m.Attendees {
		if !strings.EqualFold(a.Email, addr) {
			continue
		}
		serverAgent := a.ScheduleAgent == "" || strings.EqualFold(a.ScheduleAgent, "SERVER")
		requested := strings.EqualFold(a.PartStat, "NEEDS-ACTION") || a.PartStat == "" && a.RSVP
		if pending || !serverAgent || !requested {
			return nil
		}
		pending = true
	}
	if !pending {
		return nil
	}
	now := time.Now().UTC()
	result, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO external_calendar_invites
		(id,attendee_user_id,attendee_email,organizer_email,event_uid,calendar_object_id,summary,partstat,event_sequence,event_stamp,cancelled,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,'NEEDS-ACTION',?,?,FALSE,?,?)
		ON CONFLICT(attendee_user_id,organizer_email,event_uid) DO NOTHING`),
		NewID(), userID, addr, org, m.UID, o.ID, m.Summary, m.Sequence, m.Stamp, now, now)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrCalendarConflict
	}
	return nil
}

func (s *Store) calDAVInvitesTx(ctx context.Context, tx *sql.Tx, userID, objectID string) (map[string]*CalendarInvite, error) {
	rows, err := tx.QueryContext(ctx, s.rebind(`SELECT id,organizer_user_id,attendee_email,attendee_user_id,event_uid,calendar_object_id,summary,partstat,proposed_start,proposed_end,created_at,updated_at FROM calendar_received_invites WHERE attendee_user_id=? AND calendar_object_id=?`), userID, objectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*CalendarInvite{}
	for rows.Next() {
		inv, err := s.scanCalendarInvite(rows)
		if err != nil {
			return nil, err
		}
		out[strings.ToLower(inv.AttendeeEmail)] = inv
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if len(out) > 0 {
		var data string
		if err = tx.QueryRowContext(ctx, s.rebind(`SELECT data FROM calendar_objects WHERE id=?`), objectID).Scan(&data); err != nil {
			return nil, err
		}
		attendees, err := calutil.EventAttendees(data)
		if err != nil {
			return nil, err
		}
		active := map[string]bool{}
		for _, a := range attendees {
			active[strings.ToLower(a.Email)] = true
		}
		for email := range out {
			if !active[email] {
				delete(out, email)
			}
		}
	}
	return out, nil
}
func (s *Store) saveCalDAVAttendeeTx(ctx context.Context, tx *sql.Tx, userID string, o *CalendarObject, previous string, send bool) (*CalendarObject, error) {
	current, err := s.scanCalObject(tx.QueryRowContext(ctx, s.rebind(`SELECT id,calendar_id,uid,href_name,etag,data,size,component,dtstart,dtend,updated_at FROM calendar_objects WHERE calendar_id=? AND href_name=?`), o.CalendarID, o.HrefName))
	if err != nil {
		return nil, err
	}
	if o.ExpectedETag != "" && o.ExpectedETag != current.ETag {
		return nil, ErrCalendarConflict
	}
	invites, err := s.calDAVInvitesTx(ctx, tx, userID, current.ID)
	if err != nil {
		return nil, err
	}
	if len(invites) == 0 {
		return nil, ErrUnauthorized
	}
	var emails []string
	for email := range invites {
		emails = append(emails, email)
	}
	changes, err := calutil.CalDAVAttendeeResponses(o.Data, previous, emails)
	if err != nil {
		return nil, ErrUnauthorized
	}
	parsed, err := calutil.ParseICS(previous)
	if err != nil {
		return nil, err
	}
	serverAgent := parsed.Organizer.ScheduleAgent == "" || strings.EqualFold(parsed.Organizer.ScheduleAgent, "SERVER")
	for _, change := range changes {
		if !serverAgent {
			if change.RecurrenceID == "" {
				current.Data, err = calutil.WithAttendeeStatus(current.Data, change.Email, change.Status)
			} else {
				current.Data, err = calutil.WithOccurrenceAttendeeStatus(current.Data, change.RecurrenceID, change.Email, change.Status)
			}
			if err != nil {
				return nil, err
			}
			continue
		}
		var etag string
		if err = tx.QueryRowContext(ctx, s.rebind(`SELECT etag FROM calendar_objects WHERE id=?`), current.ID).Scan(&etag); err != nil {
			return nil, err
		}
		inv := invites[strings.ToLower(change.Email)]
		if _, err = s.replyCalendarInviteTx(ctx, tx, userID, inv.ID, change.Status, nil, nil, etag, change.RecurrenceID, send, true, ""); err != nil {
			return nil, err
		}
	}
	if serverAgent {
		if err = tx.QueryRowContext(ctx, s.rebind(`SELECT data,etag FROM calendar_objects WHERE id=?`), current.ID).Scan(&current.Data, &current.ETag); err != nil {
			return nil, err
		}
	}
	current.Data, err = calutil.MergeCalDAVPersonal(current.Data, o.Data)
	if err != nil {
		return nil, err
	}
	current.ExpectedETag = current.ETag
	if err = s.saveCalendarObjectTx(ctx, tx, current); err != nil {
		return nil, err
	}
	return current, nil
}
