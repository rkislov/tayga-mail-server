package storage

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/tayga/tms/internal/calutil"
)

// CalendarInvite tracks RSVP state for a meeting invitee.
type CalendarInvite struct {
	ID               string
	OrganizerUserID  string
	AttendeeEmail    string
	AttendeeUserID   string // may be empty for external
	EventUID         string
	CalendarObjectID string
	Summary          string
	PartStat         string
	ProposedStart    *time.Time
	ProposedEnd      *time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// BusyInterval is a free/busy busy block (no summary).
type BusyInterval struct {
	Start time.Time
	End   time.Time
}

func (s *Store) UpsertCalendarInvite(ctx context.Context, inv *CalendarInvite) (*CalendarInvite, error) {
	now := time.Now().UTC()
	inv.AttendeeEmail = strings.ToLower(strings.TrimSpace(inv.AttendeeEmail))
	if inv.PartStat == "" {
		inv.PartStat = "NEEDS-ACTION"
	}
	inv.UpdatedAt = now
	if inv.ID == "" {
		inv.ID = NewID()
		inv.CreatedAt = now
		q := s.rebind(`INSERT INTO calendar_invites
			(id, organizer_user_id, attendee_email, attendee_user_id, event_uid, calendar_object_id, summary, partstat, proposed_start, proposed_end, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
            ON CONFLICT (organizer_user_id, event_uid, attendee_email) DO UPDATE SET
            attendee_user_id=excluded.attendee_user_id, calendar_object_id=excluded.calendar_object_id,
            summary=excluded.summary, partstat=excluded.partstat, proposed_start=excluded.proposed_start,
            proposed_end=excluded.proposed_end, updated_at=excluded.updated_at
            RETURNING id, created_at`)
		var attUID any
		if inv.AttendeeUserID != "" {
			attUID = inv.AttendeeUserID
		}
		err := s.db.QueryRowContext(ctx, q,
			inv.ID, inv.OrganizerUserID, inv.AttendeeEmail, attUID, inv.EventUID, inv.CalendarObjectID,
			inv.Summary, inv.PartStat, inv.ProposedStart, inv.ProposedEnd, inv.CreatedAt, inv.UpdatedAt,
		).Scan(&inv.ID, &inv.CreatedAt)
		if err != nil {
			return nil, err
		}
		return inv, nil
	}
	q := s.rebind(`UPDATE calendar_invites SET
		attendee_email=?, attendee_user_id=?, event_uid=?, calendar_object_id=?, summary=?, partstat=?,
		proposed_start=?, proposed_end=?, updated_at=? WHERE id=?`)
	var attUID any
	if inv.AttendeeUserID != "" {
		attUID = inv.AttendeeUserID
	}
	_, err := s.db.ExecContext(ctx, q,
		inv.AttendeeEmail, attUID, inv.EventUID, inv.CalendarObjectID, inv.Summary, inv.PartStat,
		inv.ProposedStart, inv.ProposedEnd, inv.UpdatedAt, inv.ID,
	)
	if err != nil {
		return nil, err
	}
	return inv, nil
}

func (s *Store) GetCalendarInvite(ctx context.Context, id string) (*CalendarInvite, error) {
	q := s.rebind(`SELECT id, organizer_user_id, attendee_email, attendee_user_id, event_uid, calendar_object_id,
		summary, partstat, proposed_start, proposed_end, created_at, updated_at
		FROM calendar_received_invites WHERE id = ?`)
	return s.scanCalendarInvite(s.db.QueryRowContext(ctx, q, id))
}

func (s *Store) ListCalendarInvitesForUser(ctx context.Context, userID string, pendingOnly bool) ([]*CalendarInvite, error) {
	// Calendar clients may already have answered a received event while the
	// inbox still has NEEDS-ACTION. Read the attendee's own master event in
	// the same snapshot. Listing must never edit events or enqueue replies.
	q := `SELECT i.id, i.organizer_user_id, i.attendee_email, i.attendee_user_id, i.event_uid, i.calendar_object_id,
		i.summary, i.partstat, i.proposed_start, i.proposed_end, i.created_at, i.updated_at, x.organizer_email, o.data
		FROM calendar_received_invites i
		LEFT JOIN external_calendar_invites x ON i.organizer_user_id='' AND x.id=i.id AND x.cancelled=FALSE
			AND UPPER(i.partstat) IN ('NEEDS-ACTION','TENTATIVE')
		LEFT JOIN calendar_objects o ON o.id=x.calendar_object_id AND o.uid=i.event_uid
			AND EXISTS (SELECT 1 FROM calendars c WHERE c.id=o.calendar_id AND c.user_id=i.attendee_user_id)
		WHERE i.attendee_user_id = ?`
	if pendingOnly {
		q += ` AND UPPER(i.partstat) IN ('NEEDS-ACTION','TENTATIVE')`
	}
	q += ` ORDER BY i.created_at DESC`
	rows, err := s.db.QueryContext(ctx, s.rebind(q), userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*CalendarInvite
	for rows.Next() {
		var organizer, data sql.NullString
		inv, err := s.scanCalendarInvite(rows, &organizer, &data)
		if err != nil {
			return nil, err
		}
		if organizer.Valid && data.Valid {
			inv.readExternalResponse(organizer.String, data.String)
			if pendingOnly && (inv.PartStat == "ACCEPTED" || inv.PartStat == "DECLINED") {
				continue
			}
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

func (inv *CalendarInvite) readExternalResponse(organizer, data string) {
	cal, ev, err := calutil.DecodeICS(data)
	if err != nil || ev.UID != inv.EventUID || organizer == "" || !strings.EqualFold(ev.Organizer.Email, organizer) ||
		strings.EqualFold(ev.Status, "CANCELLED") || ev.Method == "CANCEL" {
		return
	}
	// MasterEvent falls back to the first exception for a detached instance.
	if master := calutil.MasterEvent(cal); master == nil || master.Props.Get("RECURRENCE-ID") != nil {
		return
	}
	var answer string
	for _, attendee := range ev.Attendees {
		if !strings.EqualFold(attendee.Email, inv.AttendeeEmail) {
			continue
		}
		switch status := strings.ToUpper(attendee.PartStat); status {
		case "ACCEPTED", "DECLINED", "TENTATIVE":
			if answer != "" && answer != status {
				return
			}
			answer = status
		default:
			return
		}
	}
	if answer != "" {
		inv.PartStat = answer
	}
}

func (s *Store) ListCalendarInvitesByEventUID(ctx context.Context, eventUID string) ([]*CalendarInvite, error) {
	q := s.rebind(`SELECT id, organizer_user_id, attendee_email, attendee_user_id, event_uid, calendar_object_id,
		summary, partstat, proposed_start, proposed_end, created_at, updated_at
		FROM calendar_received_invites WHERE event_uid = ? ORDER BY attendee_email`)
	rows, err := s.db.QueryContext(ctx, q, eventUID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*CalendarInvite
	for rows.Next() {
		inv, err := s.scanCalendarInvite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

func (s *Store) UpdateCalendarInvitePartStat(ctx context.Context, id, partstat string, proposedStart, proposedEnd *time.Time) error {
	q := s.rebind(`UPDATE calendar_invites SET partstat=?, proposed_start=?, proposed_end=?, updated_at=? WHERE id=?`)
	_, err := s.db.ExecContext(ctx, q, partstat, proposedStart, proposedEnd, time.Now().UTC(), id)
	return err
}

func (s *Store) scanCalendarInvite(row interface{ Scan(dest ...any) error }, extra ...any) (*CalendarInvite, error) {
	inv := &CalendarInvite{}
	var attUID sql.NullString
	var pStart, pEnd sql.NullTime
	fields := []any{
		&inv.ID, &inv.OrganizerUserID, &inv.AttendeeEmail, &attUID, &inv.EventUID, &inv.CalendarObjectID,
		&inv.Summary, &inv.PartStat, &pStart, &pEnd, &inv.CreatedAt, &inv.UpdatedAt,
	}
	err := row.Scan(append(fields, extra...)...)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if attUID.Valid {
		inv.AttendeeUserID = attUID.String
	}
	if pStart.Valid {
		t := pStart.Time.UTC()
		inv.ProposedStart = &t
	}
	if pEnd.Valid {
		t := pEnd.Time.UTC()
		inv.ProposedEnd = &t
	}
	return inv, nil
}

// FreeBusyForUser returns busy intervals from owned and shared calendars with freebusy|read|write rights.
func (s *Store) FreeBusyForUser(ctx context.Context, userID string, from, to time.Time) ([]BusyInterval, error) {
	return s.FreeBusyForUserExceptMeeting(ctx, userID, from, to, "", "")
}

// Excluding a booking by both UID and organizer prevents it from conflicting
// with itself on a reschedule, without hiding another organizer's meeting.
func (s *Store) FreeBusyForUserExceptMeeting(ctx context.Context, userID string, from, to time.Time, uid, organizerEmail string) ([]BusyInterval, error) {
	return s.FreeBusyForUserExceptOccurrence(ctx, userID, from, to, uid, organizerEmail, "")
}

func (s *Store) FreeBusyForUserExceptOccurrence(ctx context.Context, userID string, from, to time.Time, uid, organizerEmail, rid string) ([]BusyInterval, error) {
	user, err := s.GetUserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	calIDs := map[string]struct{}{}
	owned, err := s.ListCalendars(ctx, userID)
	if err != nil {
		return nil, err
	}
	for _, c := range owned {
		calIDs[c.ID] = struct{}{}
	}
	shared, err := s.ListSharedCalendars(ctx, userID)
	if err != nil {
		return nil, err
	}
	for _, c := range shared {
		rights, err := s.CalendarRightsForUser(ctx, c.ID, userID)
		if err != nil || rights == "" {
			continue
		}
		// any non-empty ACL grants freebusy visibility
		calIDs[c.ID] = struct{}{}
	}
	var out []BusyInterval
	for id := range calIDs {
		objs, err := s.ListCalendarObjects(ctx, id)
		if err != nil {
			return nil, err
		}
		for _, o := range objs {
			skipRID := ""
			if uid != "" && o.UID == uid {
				p, err := calutil.ParseICS(o.Data)
				if err == nil && strings.EqualFold(p.Organizer.Email, organizerEmail) {
					if rid == "" {
						continue
					}
					skipRID = rid
				}
			}
			upper := strings.ToUpper(o.Data)
			if !strings.Contains(upper, "RRULE") && !strings.Contains(upper, "RDATE") && !strings.Contains(upper, "RECURRENCE-ID") && o.DTStart != nil {
				if calutil.DeclinedBy(o.Data, user.Email) {
					continue
				}
				if strings.Contains(upper, "STATUS:CANCELLED") || strings.Contains(upper, "TRANSP:TRANSPARENT") {
					continue
				}
				start := o.DTStart.UTC()
				end := start.Add(time.Hour)
				if o.DTEnd != nil {
					end = o.DTEnd.UTC()
				}
				if start.Before(to) && end.After(from) {
					out = append(out, BusyInterval{Start: start, End: end})
				}
				continue
			}
			intervals, err := busyIntervalsForUser(o.Data, from, to, skipRID, user.Email)
			if err != nil {
				return nil, err
			}
			out = append(out, intervals...)
		}

	}
	return out, nil
}
