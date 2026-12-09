package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tayga/tms/internal/calutil"
)

// CalendarMail is an immutable scheduling message to one recipient. It is
// inserted in the same transaction as the event/RSVP/decision that produced it.
type CalendarMail struct {
	From, FromName, To, Subject, Text, ICS, Method string
}

type CalendarDelivery struct {
	Owner                                                              *BackgroundOwner
	ID, Sender, Recipient, RecipientUserID, Subject, State, LeaseToken string
	TargetMailbox                                                      string
	Kind, OriginJSON, MailScheduleID                                   string
	Data                                                               []byte
	Attempts                                                           int
	CreatedAt                                                          int64
}

func CalendarEventMail(from, name string, ev calutil.Event, cancel bool) ([]CalendarMail, error) {
	method, subject, text := "REQUEST", "Invitation: "+ev.Summary, calendarRequestText(ev)
	var ics string
	var err error
	if cancel {
		method, subject, text = "CANCEL", "Cancelled: "+ev.Summary, "This meeting has been cancelled."
		ics, err = calutil.BuildCancelICS(ev)
	} else {
		ics, err = calutil.BuildRequestICS(ev)
	}
	if err != nil {
		return nil, err
	}
	return calendarAttendeeMail(from, name, ev.Attendees, subject, text, ics, method), nil
}

func calendarRequestText(ev calutil.Event) string {
	text := "Meeting: " + ev.Summary + "\n" + calutil.FormatWhen(ev.Start, ev.End)
	if ev.VideoMeetingURL != "" {
		text += "\nVideo meeting: " + ev.VideoMeetingURL
	}
	return text
}

func calendarAttendeeMail(from, name string, attendees []calutil.Attendee, subject, text, ics, method string) []CalendarMail {
	var out []CalendarMail
	seen := map[string]bool{}
	for _, a := range attendees {
		if a.ScheduleAgent != "" && !strings.EqualFold(a.ScheduleAgent, "SERVER") {
			continue
		}
		to := strings.ToLower(strings.TrimSpace(a.Email))
		if to == "" || seen[to] || strings.EqualFold(to, from) {
			continue
		}
		seen[to] = true
		out = append(out, CalendarMail{From: from, FromName: name, To: to, Subject: subject, Text: text, ICS: ics, Method: method})
	}
	return out
}

type calendarMailSuppressedKey struct{}

// WithoutCalendarMail applies protocol SendToNone semantics: calendar copies,
// invitation state and bookings still commit together, but no mail is queued.
func WithoutCalendarMail(ctx context.Context) context.Context {
	return context.WithValue(ctx, calendarMailSuppressedKey{}, true)
}

func (s *Store) queueCalendarMail(ctx context.Context, tx *sql.Tx, mails []CalendarMail) error {
	if suppressed, _ := ctx.Value(calendarMailSuppressedKey{}).(bool); suppressed {
		return nil
	}
	options, _ := ctx.Value(calendarMailOptionsKey{}).(calendarMailOptions)
	var copies []calendarSentSnapshot
	groups := map[string]int{}
	for _, m := range mails {
		var err error
		m.ICS, err = calutil.SchedulingMailICS(m.ICS)
		if err != nil {
			return err
		}
		if actorID, _ := ctx.Value(calendarActorKey{}).(string); actorID != "" {
			var actorEmail string
			if err = tx.QueryRowContext(ctx, s.rebind(`SELECT email FROM users WHERE id=? AND enabled=TRUE`), actorID).Scan(&actorEmail); err != nil {
				return err
			}
			if !strings.EqualFold(actorEmail, m.From) {
				m.ICS, err = calutil.WithSchedulingActor(m.ICS, m.From, actorEmail)
				if err != nil {
					return err
				}
			}
		}
		// Booking resources receive calendar objects, not invitation mail.
		if m.Method == "REQUEST" || m.Method == "CANCEL" {
			var n int
			if err := tx.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM calendar_resources WHERE LOWER(email)=LOWER(?) AND enabled=1`), m.To).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				continue
			}
		}
		if options.SaveCopy && (m.Method == "REQUEST" || m.Method == "CANCEL" || m.Method == "REPLY" || m.Method == "COUNTER") {
			key := m.From + "\x00" + m.Method + "\x00" + m.Subject + "\x00" + m.Text + "\x00" + m.ICS
			index, found := groups[key]
			if !found {
				index = len(copies)
				groups[key] = index
				copies = append(copies, calendarSentSnapshot{Mail: m})
			}
			copies[index].Recipients = append(copies[index].Recipients, m.To)
		}
		// Resolve a local identity now: an account deleted before delivery must
		// never turn a previously local invitation into an external email.
		userID, err := s.calendarRecipientTx(ctx, tx, m.To)
		if err != nil {
			return err
		}
		if err = s.calendarMailDownloadLinks(ctx, tx, &m); err != nil {
			return err
		}
		id, now := NewID(), time.Now().UTC()
		if userID != "" && (m.Method == "REQUEST" || m.Method == "CANCEL" || m.Method == "REPLY") {
			if _, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO calendar_scheduling_inbox(id,user_id,data,etag,created_at) VALUES(?,?,?,?,?)`), id, userID, m.ICS, ContentETag(m.ICS), now); err != nil {
				return err
			}
		}

		raw := calutil.IMIPMessage(m.From, m.FromName, m.To, m.Subject, m.Text, m.ICS, m.Method, id, now)
		raw, err = s.calendarActorMailTx(ctx, tx, m.From, raw)
		if err != nil {
			return err
		}
		if err = s.queueEWSMeetingCopies(ctx, tx, m, userID, raw, now); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO calendar_deliveries(id,sender,recipient,recipient_user_id,subject,data,next_attempt,created_at) VALUES(?,?,?,?,?,?,?,?)`), id, m.From, m.To, userID, m.Subject, raw, now.UnixMilli(), now.UnixNano())
		if err != nil {
			return err
		}
	}
	for _, copy := range copies {
		if err := s.queueCalendarSentCopy(ctx, tx, copy); err != nil {
			return err
		}
	}
	return nil
}

// Claim uses a conditional update on both backends. Only the winner returns
// the job, and an expired worker cannot commit with an old fencing token.
func (s *Store) ClaimCalendarDelivery(ctx context.Context) (*CalendarDelivery, error) {
	return s.ClaimCalendarDeliveryByID(ctx, "", nil)
}
func (s *Store) ClaimCalendarDeliveryByID(ctx context.Context, id string, owner *BackgroundOwner) (*CalendarDelivery, error) {
	clock := s.jobClock()
	filter := ""
	args := []any{}
	if id != "" {
		filter = " AND id=?"
		args = append(args, id)
	}
	job := &CalendarDelivery{Owner: owner}
	tx, err := s.beginJobWrite(ctx, "calendar_deliveries")
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	q := `SELECT id,sender,recipient,recipient_user_id,subject,COALESCE((SELECT data FROM mail_send_schedules WHERE id=calendar_deliveries.mail_schedule_id),data),state,attempts,created_at,target_mailbox,kind,origin_json,COALESCE(mail_schedule_id,'') FROM calendar_deliveries WHERE (kind<>'welcome' OR EXISTS(SELECT 1 FROM users WHERE users.id=calendar_deliveries.welcome_user_id AND users.enabled=TRUE)) AND state<>'done' AND next_attempt<=` + clock + ` AND lease_until<=` + clock + filter + ` ORDER BY created_at,id LIMIT 1`
	if err = tx.QueryRowContext(ctx, s.rebind(q), args...).Scan(&job.ID, &job.Sender, &job.Recipient, &job.RecipientUserID, &job.Subject, &job.Data, &job.State, &job.Attempts, &job.CreatedAt, &job.TargetMailbox, &job.Kind, &job.OriginJSON, &job.MailScheduleID); err != nil {
		return nil, mapErr(err)
	}
	if err = s.checkJobOwnerTx(ctx, tx, owner, job.RecipientUserID); err != nil {
		return nil, err
	}
	job.LeaseToken = NewID()
	err = tx.QueryRowContext(ctx, s.rebind(`UPDATE calendar_deliveries SET lease_token=?,lease_until=`+clock+`+120000,attempts=attempts+1 WHERE id=? AND recipient_user_id=? AND state=? AND state<>'done' AND next_attempt<=`+clock+` AND lease_until<=`+clock+` RETURNING attempts`), job.LeaseToken, job.ID, job.RecipientUserID, job.State).Scan(&job.Attempts)
	if err != nil {
		return nil, mapErr(err)
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return job, nil
}

func (s *Store) RetryCalendarDelivery(ctx context.Context, job *CalendarDelivery, cause string) error {
	backoff := 5 * time.Second
	for i := 1; i < job.Attempts && backoff < time.Hour; i++ {
		backoff *= 2
	}
	if backoff > time.Hour {
		backoff = time.Hour
	}
	if len(cause) > 1024 {
		cause = cause[:1024]
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.checkJobOwnerTx(ctx, tx, job.Owner, job.RecipientUserID); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, s.rebind(`UPDATE calendar_deliveries SET lease_until=0,lease_token='',next_attempt=`+s.jobClock()+`+?,last_error=? WHERE id=? AND lease_token=? AND state<>'done' AND lease_until>`+s.jobClock()), backoff.Milliseconds(), cause, job.ID, job.LeaseToken)
	if err = jobLeaseResult(result, err); err != nil {
		return err
	}
	return tx.Commit()
}

// CommitCalendarDelivery atomically hands mail to SMTP or inserts it in the
// local mailbox and records the receipt. Deletion of that message/outbound row
// afterwards does not cause the job to send it again.
func (s *Store) CommitCalendarDelivery(ctx context.Context, job *CalendarDelivery, message *Message) error {
	return s.commitLocalOrRemoteDelivery(ctx, job, message, nil)
}

// CommitWelcomeDelivery fences filesystem publication inside the SQL receipt
// transaction. A worker whose lease expired cannot create an orphan copy after
// another worker committed and the user moved the delivered message.
// build must perform filesystem work only: it must not call storage methods.
func (s *Store) CommitWelcomeDelivery(ctx context.Context, job *CalendarDelivery, build func() (*Message, error)) error {
	if job.Kind != "welcome" || build == nil {
		return ErrUnauthorized
	}
	return s.commitLocalOrRemoteDelivery(ctx, job, nil, build)
}

// CommitLocalCalendarDelivery validates the lease before executing filesystem
// publication and atomically records the message receipt for every local kind.
func (s *Store) CommitLocalCalendarDelivery(ctx context.Context, job *CalendarDelivery, build func() (*Message, error)) error {
	if job.RecipientUserID == "" || build == nil {
		return ErrUnauthorized
	}
	return s.commitLocalOrRemoteDelivery(ctx, job, nil, build)
}

func (s *Store) commitLocalOrRemoteDelivery(ctx context.Context, job *CalendarDelivery, message *Message, build func() (*Message, error)) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.boundBackgroundTx(ctx, tx); err != nil {
		return err
	}
	if err = s.checkJobOwnerTx(ctx, tx, job.Owner, job.RecipientUserID); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, s.rebind(`UPDATE calendar_deliveries SET state='notifying' WHERE id=? AND lease_token=? AND state='pending' AND lease_until>`+s.jobClock()), job.ID, job.LeaseToken)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrCalendarConflict
	}
	var target, recipientUserID, kind string
	if err = tx.QueryRowContext(ctx, s.rebind(`SELECT target_mailbox,recipient_user_id,kind FROM calendar_deliveries WHERE id=?`), job.ID).Scan(&target, &recipientUserID, &kind); err != nil {
		return err
	}
	jobTarget := job.TargetMailbox
	if jobTarget == "" {
		jobTarget = "INBOX"
	}
	if kind == "welcome" && (recipientUserID == "" || job.RecipientUserID == "" || target != "INBOX") {
		return ErrUnauthorized
	}
	if kind != job.Kind || target != jobTarget || recipientUserID != job.RecipientUserID || target == "Sent" && recipientUserID == "" {
		return ErrUnauthorized
	}
	if build != nil {
		message, err = build()
		if err != nil {
			return err
		}
		if err = s.checkJobOwnerTx(ctx, tx, job.Owner, job.RecipientUserID); err != nil {
			return err
		}
	}
	messageID := "<" + job.ID + "@tayga>"
	if job.MailScheduleID != "" {
		if err = tx.QueryRowContext(ctx, s.rebind("SELECT message_id FROM mail_send_schedules WHERE id=?"), job.MailScheduleID).Scan(&messageID); err != nil {
			return err
		}
	}
	if job.RecipientUserID != "" {
		if message == nil {
			return fmt.Errorf("local calendar mail is missing")
		}
		var owner, mailbox string
		if err = tx.QueryRowContext(ctx, s.rebind(`SELECT user_id,name FROM mailboxes WHERE id=?`), message.MailboxID).Scan(&owner, &mailbox); err != nil {
			return err
		}
		if owner != job.RecipientUserID {
			return ErrUnauthorized
		}
		if job.TargetMailbox == "Sent" {
			if mailbox != "Sent" {
				return ErrUnauthorized
			}
			message.Flags = `\Seen`
		}
		message.ID = job.ID
		if job.OriginJSON != OutboundDSNOrigin {
			message.MessageID = messageID
		}
		if _, err = s.insertMessageTx(ctx, tx, message, ""); err != nil {
			return err
		}
	} else {
		now := time.Now().UTC()
		_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO outbound_queue(id,envelope_from,envelope_to,message_id,data,attempts,max_attempts,next_attempt_at,last_error,created_at,updated_at) VALUES(?,?,?,?,?,0,8,?,'',?,?)`), job.ID, job.Sender, job.Recipient, messageID, job.Data, now, now, now)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) CompleteCalendarDelivery(ctx context.Context, job *CalendarDelivery) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.checkJobOwnerTx(ctx, tx, job.Owner, job.RecipientUserID); err != nil {
		return err
	}
	if job.MailScheduleID != "" {
		// Serialize completion of the jobs sharing one immutable MIME payload.
		if _, err := tx.ExecContext(ctx, s.rebind("UPDATE mail_send_schedules SET send_at=send_at WHERE id=?"), job.MailScheduleID); err != nil {
			return err
		}
	}
	result, err := tx.ExecContext(ctx, s.rebind(`UPDATE calendar_deliveries SET state='done',data=?,completed_at=`+s.jobClock()+`,lease_until=0,lease_token='',last_error='' WHERE id=? AND lease_token=? AND state='notifying' AND lease_until>`+s.jobClock()), []byte{}, job.ID, job.LeaseToken)
	if err = jobLeaseResult(result, err); err != nil {
		if errors.Is(err, ErrJobLease) {
			return ErrCalendarConflict
		}
		return err
	}
	if job.MailScheduleID != "" {
		q := "UPDATE mail_send_schedules SET data=? WHERE id=? AND NOT EXISTS(SELECT 1 FROM calendar_deliveries WHERE mail_schedule_id=? AND state<>'done')"
		if _, err := tx.ExecContext(ctx, s.rebind(q), []byte{}, job.MailScheduleID, job.MailScheduleID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteCalendarObjectWithMail prevents stale cancellation and queues CANCEL
// in the very transaction that removes the organizer's resource.
func (s *Store) DeleteCalendarObjectWithMail(ctx context.Context, o *CalendarObject, mails []CalendarMail) error {
	return s.deleteCalendarObject(ctx, o, mails, "")
}

func (s *Store) deleteCalendarObject(ctx context.Context, o *CalendarObject, mails []CalendarMail, actorID string) error {
	ctx = withCalendarActor(ctx, actorID)
	tx, err := s.beginCalendarWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stored, err := s.scanCalObject(tx.QueryRowContext(ctx, s.rebind(`SELECT id,calendar_id,uid,href_name,etag,data,size,component,dtstart,dtend,updated_at FROM calendar_objects WHERE id=?`), o.ID))
	if err == ErrNotFound {
		return ErrCalendarConflict
	}
	if err != nil {
		return err
	}
	if (o.ExpectedScheduleTag == "" || o.StrictETag) && stored.ETag != o.ETag || stored.CalendarID != o.CalendarID {
		return ErrCalendarConflict
	}
	if err = s.calendarSchedulePreconditionTx(ctx, tx, o, stored.ID, stored.ETag); err != nil {
		return err
	}
	o = stored
	var actorEmail string
	if actorID != "" {
		if actorEmail, _, err = s.calendarWriterTx(ctx, tx, actorID, o.CalendarID); err != nil {
			return err
		}
	}

	if options, calDAV := ctx.Value(calDAVSchedulingKey{}).(calDAVSchedulingOptions); calDAV && options.Reply {
		parsed, e := calutil.ParseICS(o.Data)
		if e != nil {
			return e
		}
		if parsed.Organizer.Email != "" && !strings.EqualFold(parsed.Organizer.Email, actorEmail) && (parsed.Organizer.ScheduleAgent == "" || strings.EqualFold(parsed.Organizer.ScheduleAgent, "SERVER")) {
			invites, e := s.calDAVInvitesTx(ctx, tx, actorID, o.ID)
			if e != nil {
				return e
			}
			for _, inv := range invites {
				if _, e = s.replyCalendarInviteTx(ctx, tx, actorID, inv.ID, "DECLINED", nil, nil, o.ETag, "", true, true, ""); e != nil {
					return e
				}
				if e = tx.QueryRowContext(ctx, s.rebind(`SELECT etag FROM calendar_objects WHERE id=?`), o.ID).Scan(&o.ETag); e != nil {
					return e
				}
			}
		}
	}
	res, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM calendar_objects WHERE id=? AND etag=?`), o.ID, o.ETag)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrCalendarConflict
	}
	if p, e := calutil.ParseICS(o.Data); e == nil {
		cancelled := *o
		p.Sequence = calutil.NextSequence(o.Data)
		cancelled.Data, e = calutil.BuildCancelICS(p.Event)
		if e != nil {
			return e
		}
		if actorID == "" || strings.EqualFold(p.Organizer.Email, actorEmail) {
			if e = s.bookCalendarResourcesTx(ctx, tx, &cancelled, o.Data); e != nil {
				return e
			}
		}
		if actorID != "" {
			// Deleting one's received copy must never cancel the organizer's meeting.
			if strings.EqualFold(p.Organizer.Email, actorEmail) {
				mails, e = s.syncCalendarMeetingTx(ctx, tx, actorID, &cancelled, o.Data)
				if e != nil {
					return e
				}
			}
		}
	}

	if _, err = tx.ExecContext(ctx, s.rebind(`UPDATE calendars SET ctag=? WHERE id=?`), newCTag(), o.CalendarID); err != nil {
		return err
	}
	if err = s.queueCalendarMail(ctx, tx, mails); err != nil {
		return err
	}
	return tx.Commit()
}
