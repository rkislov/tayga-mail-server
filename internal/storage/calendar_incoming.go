// SPDX-License-Identifier: Apache-2.0
package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"log/slog"
	"net/mail"
	"strings"
	"time"

	"github.com/tayga/tms/internal/calutil"
)

// Use the owner of the actual delivery, never a mailbox from the MIME headers.
// The message is already durable. A calendar error must not trigger SMTP redelivery.
func CalendarMailDelivered(ctx context.Context, store Driver, userID, folder string, raw []byte) {
	if !CalendarMailFolder(folder) {
		return
	}
	if _, err := store.ImportCalendarMail(ctx, userID, raw); err != nil {
		slog.Warn("calendar invitation import failed", "owner", userID, "error_type", fmt.Sprintf("%T", err))
	}
}

func CalendarMailFolder(folder string) bool {
	for _, part := range strings.FieldsFunc(strings.ToLower(folder), func(r rune) bool { return r == '/' || r == '.' }) {
		switch strings.TrimSpace(part) {
		case "sent", "sent items", "outbox", "drafts", "junk", "junk email", "spam", "trash", "deleted items", "quarantine", "спам", "карантин", "корзина", "удаленные", "удалённые", "отправленные", "черновики":
			return false
		}
	}
	return folder != ""
}

// Page only over the caller's own mail. Sort by receipt order so that a
// detached occurrence normally follows its master during historical import.
func (s *Store) CalendarMailPage(ctx context.Context, userID, after string, limit int) ([]Message, error) {
	return s.calendarMailPage(ctx, userID, after, limit, false)
}

// History orders the revisions separately. Page by a stable key even if a
// previously read message is deleted or moved while a long scan is running.
func (s *Store) CalendarHistoryPage(ctx context.Context, userID, after string, limit int) ([]Message, error) {
	return s.calendarMailPage(ctx, userID, after, limit, true)
}

func (s *Store) calendarMailPage(ctx context.Context, userID, after string, limit int, history bool) ([]Message, error) {
	if userID == "" || limit < 1 || limit > 100 {
		return nil, ErrUnauthorized
	}
	q := `SELECT m.id,m.size,m.file_path,b.name,m.flags FROM messages m JOIN mailboxes b ON b.id=m.mailbox_id
 WHERE b.user_id=? AND m.size<=?`
	args := []any{userID, calutil.MaxInvitationMail}
	order := " ORDER BY m.internal_date,m.id LIMIT ?"
	if history {
		q += " AND m.id>?"
		args = append(args, after)
		order = " ORDER BY m.id LIMIT ?"
	} else if after != "" {
		q += ` AND (m.internal_date,m.id)>(SELECT a.internal_date,a.id FROM messages a JOIN mailboxes ab ON ab.id=a.mailbox_id WHERE a.id=? AND ab.user_id=?)`
		args = append(args, after, userID)
	}
	rows, err := s.db.QueryContext(ctx, s.rebind(q+order), append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var msg Message
		var folder string
		if err := rows.Scan(&msg.ID, &msg.Size, &msg.FilePath, &folder, &msg.Flags); err != nil {
			return nil, err
		}
		if !CalendarMailFolder(folder) || strings.Contains(strings.ToLower(msg.Flags), `\deleted`) {
			msg.FilePath = ""
		}
		out = append(out, msg)
	}
	return out, rows.Err()
}

func (s *Store) externalAttendee(ctx context.Context, tx *sql.Tx, userID string, m *calutil.IncomingMeeting) (string, error) {
	var own string
	if err := tx.QueryRowContext(ctx, s.rebind(`SELECT email FROM users WHERE id=? AND enabled=TRUE`), userID).Scan(&own); err != nil {
		return "", err
	}
	for _, a := range m.Attendees {
		if strings.EqualFold(a.Email, own) {
			return strings.ToLower(own), nil
		}
	}
	// Avoid resolving a long list of unrelated domains one address at a time.
	if len(m.Attendees) == 0 {
		return "", nil
	}
	rows, err := tx.QueryContext(ctx, s.rebind(`SELECT a.local_part,d.name FROM aliases a JOIN domains d ON d.id=a.domain_id WHERE a.user_id=?
 UNION SELECT u.local_part,da.name FROM users u JOIN domain_aliases da ON da.domain_id=u.domain_id WHERE u.id=?
 UNION SELECT a.local_part,da.name FROM aliases a JOIN domain_aliases da ON da.domain_id=a.domain_id WHERE a.user_id=?`), userID, userID, userID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	aliases := map[string]bool{}
	for rows.Next() {
		var local, domain string
		if err = rows.Scan(&local, &domain); err != nil {
			return "", err
		}
		aliases[strings.ToLower(local+"@"+domain)] = true
	}
	if err = rows.Err(); err != nil {
		return "", err
	}
	for _, a := range m.Attendees {
		if alias := strings.ToLower(a.Email); aliases[alias] {
			if addr, e := mail.ParseAddress(alias); e == nil && addr.Address == alias {
				return alias, nil
			}
		}
	}
	return "", nil
}

// ImportCalendarMail is shared by live delivery and explicit historical
// import. Only a deliberate RSVP can enqueue mail to the organizer.
func (s *Store) ImportCalendarMail(ctx context.Context, userID string, raw []byte) (bool, error) {
	return s.importInvitation(ctx, userID, calutil.IncomingInvitation(raw), false, nil)
}

// Historical imports never send RSVP, enqueue old iTIP messages, or take
// ownership of an appointment that merely happens to have the same UID.
func (s *Store) ImportCalendarHistory(ctx context.Context, userID string, raw []byte, owner *BackgroundOwner) (bool, error) {
	return s.importInvitation(ctx, userID, calutil.IncomingInvitation(raw), true, owner)
}
func (s *Store) importInvitation(ctx context.Context, userID string, m *calutil.IncomingMeeting, history bool, owner *BackgroundOwner) (bool, error) {
	if m == nil || (history && m.HistorySource == "") {
		return false, nil
	}
	org := strings.ToLower(m.Organizer.Email)
	tx, err := s.beginCalendarWrite(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if owner != nil {
		if err = s.checkJobOwnerTx(ctx, tx, owner, userID); err != nil {
			return false, err
		}
	}
	if id, e := s.calendarRecipientTx(ctx, tx, org); e != nil || id != "" {
		return false, e
	}
	addr, err := s.externalAttendee(ctx, tx, userID, m)
	if err != nil {
		return false, err
	}
	var id, oldAddr string
	var objectID sql.NullString
	var seq int
	var stamp int64
	var cancelled bool
	err = tx.QueryRowContext(ctx, s.rebind(`SELECT id,attendee_email,calendar_object_id,event_sequence,event_stamp,cancelled FROM external_calendar_invites
 WHERE attendee_user_id=? AND organizer_email=? AND event_uid=?`), userID, org, m.UID).Scan(&id, &oldAddr, &objectID, &seq, &stamp, &cancelled)
	if err != nil && err != sql.ErrNoRows {
		return false, err
	}
	existing := err == nil
	if addr == "" && m.Method == "CANCEL" && existing && len(m.Attendees) == 0 {
		addr = oldAddr
	}
	if addr == "" {
		return false, nil
	}
	if m.RecurrenceID != "" {
		if !objectID.Valid || cancelled || oldAddr != addr || m.Sequence < seq {
			return false, nil
		}
	} else if existing && !m.Newer(seq, stamp, cancelled) {
		return false, nil
	}
	var obj *CalendarObject
	if objectID.Valid {
		obj, err = s.externalObjectTx(ctx, tx, userID, objectID.String, m.UID, org)
		if err != nil {
			return false, err
		}
	}
	var adopted bool
	status, summary := "NEEDS-ACTION", m.Summary
	if m.Method == "CANCEL" {
		status = "CANCELLED"
	}
	if !existing {
		id = NewID()
		// Adopt only an unambiguous received copy, never a same-UID local appointment.
		copies, e := s.participantCopiesTx(ctx, tx, userID, m.UID, org, "")
		if e != nil {
			return false, e
		}
		if history && len(copies) == 0 {
			var collision bool
			if err = tx.QueryRowContext(ctx, s.rebind(`SELECT EXISTS(SELECT 1 FROM calendar_objects o JOIN calendars c ON o.calendar_id=c.id WHERE c.user_id=? AND o.uid=?)`), userID, m.UID).Scan(&collision); err != nil {
				return false, err
			}
			if collision {
				return false, nil
			}
		}
		if len(copies) > 1 {
			return false, nil
		}
		if len(copies) == 1 {
			cal, prior, e := calutil.DecodeICS(copies[0].Data)
			if e != nil || prior.Sequence > m.Sequence {
				return false, nil
			}
			if history && prior.Sequence == m.Sequence {
				// A saved CalDAV copy may already contain the user's answer.
				ev := calutil.MasterEvent(cal)
				if ev == nil || strings.EqualFold(prior.Status, "CANCELLED") {
					return false, nil
				}
				var prevStamp int64
				if stamp := ev.Props.Get("DTSTAMP"); stamp != nil {
					if dt, e := stamp.DateTime(time.UTC); e == nil {
						prevStamp = dt.Unix()
					}
				}
				if m.Method == "REQUEST" && (!m.Newer(prior.Sequence, prevStamp, false) || m.SameRequest(copies[0].Data)) {
					adopted = true
					m.Stamp = max(prevStamp, m.Stamp)
					summary = prior.Summary
					objectID = sql.NullString{String: copies[0].ID, Valid: true}
				} else if !m.Newer(prior.Sequence, prevStamp, false) {
					return false, nil
				}
			}
			matched := false
			for _, guest := range prior.Attendees {
				if strings.EqualFold(guest.Email, addr) {
					matched = true
					if adopted && guest.PartStat != "" {
						status = guest.PartStat
					}
				}
			}
			if !matched {
				return false, nil
			}
			obj = copies[0]
		}
	}
	previous := ""
	if obj != nil {
		previous = obj.Data
	}
	if existing && !cancelled && oldAddr == addr && seq == m.Sequence && m.SameRequest(previous) {
		// Advance the ordering watermark without reopening the attendee's
		// reply, changing their ETag or notifying the CalDAV Inbox again.
		if _, err = tx.ExecContext(ctx, s.rebind("UPDATE external_calendar_invites SET event_stamp=? WHERE id=?"), m.Stamp, id); err != nil {
			return false, err
		}
		return false, tx.Commit()
	}
	var data string
	if !adopted {
		data, err = m.Apply(previous, addr, status)
		if err != nil {
			return false, err
		}
	}
	if data != "" {
		if obj == nil {
			obj, err = s.newExternalCalendarObjectTx(ctx, tx, userID, m.UID, org)
			if err != nil {
				return false, err
			}
		} else {
			obj.ExpectedETag = obj.ETag
		}
		parsed, e := calutil.ParseICS(data)
		if e != nil {
			return false, e
		}
		summary = parsed.Summary
		obj.Data, obj.Component, obj.DTStart, obj.DTEnd = data, "VEVENT", parsed.Start, parsed.End
		if err = s.saveCalendarObjectTx(ctx, tx, obj); err != nil {
			return false, err
		}
		objectID = sql.NullString{String: obj.ID, Valid: true}
	} else if !adopted && (m.Method != "CANCEL" || m.RecurrenceID != "") {
		return false, nil
	}
	now := time.Now().UTC()
	if m.RecurrenceID == "" {
		_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO external_calendar_invites
  (id,attendee_user_id,attendee_email,organizer_email,event_uid,calendar_object_id,summary,partstat,event_sequence,event_stamp,cancelled,created_at,updated_at)
  VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(attendee_user_id,organizer_email,event_uid) DO UPDATE SET
  attendee_email=excluded.attendee_email,calendar_object_id=excluded.calendar_object_id,summary=excluded.summary,partstat=excluded.partstat,
  event_sequence=excluded.event_sequence,event_stamp=excluded.event_stamp,cancelled=excluded.cancelled,updated_at=excluded.updated_at`),
			id, userID, addr, org, m.UID, objectID, summary, status, m.Sequence, m.Stamp, m.Method == "CANCEL", now, now)
		if err != nil {
			return false, err
		}
	}
	// Deliver only applied revisions to the scheduling Inbox. A tombstone
	// without a matching event is for deduplication only. Never re-send this
	// mail or expose the participant's private alarms in the scheduling data.
	if objectID.Valid && !history {
		if err = s.addSchedulingMessageTx(ctx, tx, NewID(), userID, m.InboxData, now); err != nil {
			return false, err
		}
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) externalObjectTx(ctx context.Context, tx *sql.Tx, userID, objectID, uid, org string) (*CalendarObject, error) {
	q := `SELECT o.id,o.calendar_id,o.uid,o.href_name,o.etag,o.data,o.size,o.component,o.dtstart,o.dtend,o.updated_at
 FROM calendar_objects o JOIN calendars c ON o.calendar_id=c.id WHERE o.id=? AND o.uid=? AND c.user_id=?`
	if s.dialect == DialectPostgres {
		q += " FOR UPDATE OF o"
	}
	o, err := s.scanCalObject(tx.QueryRowContext(ctx, s.rebind(q), objectID, uid, userID))
	if err != nil {
		return nil, err
	}
	event, e := calutil.ParseICS(o.Data)
	if e != nil || !strings.EqualFold(event.Organizer.Email, org) || event.UID != uid {
		return nil, ErrCalendarConflict
	}
	return o, nil
}

func (s *Store) newExternalCalendarObjectTx(ctx context.Context, tx *sql.Tx, userID, uid, org string) (*CalendarObject, error) {
	// Honor the selected owned calendar. A shared calendar never receives
	// another user's unsolicited mail. Use the existing collision fallback.
	var calID string
	err := tx.QueryRowContext(ctx, s.rebind(`SELECT c.id FROM calendars c JOIN settings s ON s.value=c.id
 WHERE s.key=? AND c.user_id=? AND NOT EXISTS(SELECT 1 FROM calendar_objects o WHERE o.calendar_id=c.id AND o.uid=?)`), "calendar.default."+userID, userID, uid).Scan(&calID)
	if err == sql.ErrNoRows {
		return s.newParticipantCopyTx(ctx, tx, userID, fmt.Sprintf("external-%x", sha256.Sum256([]byte(org))), org, uid)
	}
	if err != nil {
		return nil, err
	}
	return &CalendarObject{CalendarID: calID, UID: uid, HrefName: NewID() + ".ics", CreateOnly: true}, nil
}

func (s *Store) syncExternalResponseTx(ctx context.Context, tx *sql.Tx, inv *CalendarInvite, status string) error {
	if inv.PartStat == status {
		return nil
	}
	inv.PartStat, inv.UpdatedAt = status, time.Now().UTC()
	_, err := tx.ExecContext(ctx, s.rebind(`UPDATE external_calendar_invites SET partstat=?,updated_at=? WHERE id=?`), status, inv.UpdatedAt, inv.ID)
	return err
}

func (s *Store) replyExternalTx(ctx context.Context, tx *sql.Tx, userID, inviteID, status, etag, rid string, sendMail bool, comment ...string) (*CalendarInvite, error) {
	q := `SELECT id,organizer_user_id,attendee_email,attendee_user_id,event_uid,calendar_object_id,
 summary,partstat,proposed_start,proposed_end,created_at,updated_at FROM calendar_received_invites WHERE id=? AND organizer_user_id=''`
	inv, err := s.scanCalendarInvite(tx.QueryRowContext(ctx, s.rebind(q), inviteID))
	if err != nil {
		return nil, err
	}
	if inv.AttendeeUserID != userID {
		if err = s.calendarReplyDelegateTx(ctx, tx, userID, inv); err != nil {
			return nil, err
		}
	}
	var organizer, name string
	err = tx.QueryRowContext(ctx, s.rebind(`SELECT e.organizer_email,u.display_name FROM external_calendar_invites e JOIN users u ON e.attendee_user_id=u.id WHERE e.id=? AND e.cancelled=FALSE AND u.enabled=TRUE`), inviteID).Scan(&organizer, &name)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if owner, e := s.calendarRecipientTx(ctx, tx, inv.AttendeeEmail); e != nil || owner != inv.AttendeeUserID {
		return nil, ErrUnauthorized
	}
	obj, err := s.externalObjectTx(ctx, tx, inv.AttendeeUserID, inv.CalendarObjectID, inv.EventUID, organizer)
	if err != nil {
		return nil, err
	}
	if etag != "" && obj.ETag != etag {
		return nil, ErrCalendarConflict
	}
	p, err := calutil.ParseICS(obj.Data)
	if err != nil || strings.EqualFold(p.Status, "CANCELLED") {
		return nil, ErrNotFound
	}
	if rid != "" {
		occ, e := calutil.GetOccurrence(obj.Data, rid)
		if e != nil || strings.EqualFold(occ.Status, "CANCELLED") || !strings.EqualFold(occ.Organizer.Email, organizer) {
			return nil, ErrCalendarConflict
		}
		p = occ.ParseResult
	}
	matched := false
	for _, a := range p.Attendees {
		if strings.EqualFold(a.Email, inv.AttendeeEmail) {
			matched = true
			if strings.EqualFold(a.PartStat, status) {
				// A repeated RSVP repairs a stale inbox without resending mail.
				// An occurrence never changes the response to the whole series.
				if rid == "" {
					if err := s.syncExternalResponseTx(ctx, tx, inv, status); err != nil {
						return nil, err
					}
				}
				return inv, nil
			}
		}
	}
	if !matched {
		return nil, ErrUnauthorized
	}
	obj.ExpectedETag = obj.ETag
	if rid == "" {
		obj.Data, err = calutil.WithAttendeeStatus(obj.Data, inv.AttendeeEmail, status)
	} else {
		obj.Data, err = calutil.WithOccurrenceAttendeeStatus(obj.Data, rid, inv.AttendeeEmail, status)
	}
	if err != nil {
		return nil, ErrCalendarConflict
	}
	if err = s.saveCalendarObjectTx(ctx, tx, obj); err != nil {
		return nil, err
	}
	if rid == "" {
		if err = s.syncExternalResponseTx(ctx, tx, inv, status); err != nil {
			return nil, err
		}
	}
	if sendMail {
		note := ""
		if len(comment) > 0 {
			note = comment[0]
		}
		ics, err := calutil.ExternalReply(p, calutil.Attendee{Email: inv.AttendeeEmail, Name: name, PartStat: status, Role: "REQ-PARTICIPANT"}, note)
		if err != nil {
			return nil, err
		}
		reply := CalendarMail{From: inv.AttendeeEmail, FromName: name, To: organizer, Subject: "Re: " + inv.Summary + " (" + strings.ToLower(status) + ")",
			Text: inv.AttendeeEmail + " responded: " + status + "\n" + note, ICS: ics, Method: "REPLY"}
		if err = s.queueCalendarMail(ctx, tx, []CalendarMail{reply}); err != nil {
			return nil, err
		}
	}
	return inv, nil
}
