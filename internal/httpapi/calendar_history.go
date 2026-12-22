// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/tayga/tms/internal/calutil"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
)

// Only counters and a renewable claim are persisted. After a crash a new
// worker repeats the scan, with the invitation ledger providing idempotency.
type calendarHistoryJob struct {
	State    string    `json:"state"`
	Claim    string    `json:"claim,omitempty"`
	Until    time.Time `json:"until"`
	Attempts int       `json:"attempts"`
	Scanned  int       `json:"scanned"`
	Excluded int       `json:"excluded"`
	Oversize int       `json:"oversize"`
	Failed   int       `json:"failed"`
	Yandex   int       `json:"yandex"`
	Exchange int       `json:"exchange"`
	Applied  int       `json:"applied"`
}

func (s *Server) runCalendarHistory(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		jobs, err := s.store.CalendarHistoryJobs(ctx)
		if err != nil && ctx.Err() == nil {
			s.log.Warn("calendar history queue unavailable")
		}
		for key, raw := range jobs {
			if ctx.Err() != nil {
				return
			}
			if err := s.processCalendarHistory(ctx, key, raw); err != nil && ctx.Err() == nil && !errors.Is(err, storage.ErrJobLease) {
				s.log.Warn("calendar history scan incomplete")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) processCalendarHistory(ctx context.Context, key, raw string) error {
	userID, ok := strings.CutPrefix(key, storage.CalendarHistoryPrefix)
	var prior calendarHistoryJob
	if !ok || userID == "" || json.Unmarshal([]byte(raw), &prior) != nil {
		return nil
	}
	switch prior.State {
	case "queued":
	case "running", "retry":
		if prior.Until.After(time.Now()) {
			return nil
		}
	default:
		return nil
	}
	ms, err := s.jobMailstore(ctx, userID)
	if err != nil {
		return err
	}
	user, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		return err
	}
	if user == nil || !user.Enabled {
		return nil
	}
	job := calendarHistoryJob{State: "running", Claim: storage.NewID(), Attempts: prior.Attempts + 1}
	save := func() error {
		next, e := json.Marshal(job)
		if e != nil {
			return e
		}
		won, e := s.store.CompareAndSwapSetting(ctx, key, raw, string(next))
		if e != nil {
			return e
		}
		if !won {
			return storage.ErrJobLease
		}
		raw = string(next)
		return nil
	}
	renew := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if time.Until(job.Until) > 90*time.Second {
			return nil
		}
		job.Until = time.Now().UTC().Add(2 * time.Minute)
		return save()
	}
	if err = renew(); err != nil {
		return err
	}
	err = s.scanCalendarHistory(ctx, userID, ms, &job, renew)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, storage.ErrJobLease) {
		return err
	}
	job.Claim = ""
	job.Until = time.Time{}
	job.State = "done"
	if err != nil || job.Failed > 0 {
		job.State = "failed"
		if job.Attempts < 3 {
			job.State = "retry"
			job.Until = time.Now().UTC().Add(time.Duration(job.Attempts) * time.Minute)
		}
		if err == nil {
			err = errors.New("calendar history: some messages could not be processed")
		}
	}
	if e := save(); e != nil {
		return e
	}
	return err
}

// Keep just the ordering metadata. Read originals again through the mailbox
// owner after sorting. No temporary copy of a message is written to disk.
type historyRevision struct {
	messageID, uid, organizer, recurrence string
	sequence                              int
	stamp                                 int64
	cancel                                bool
}

func compareHistory(a, b historyRevision) int {
	for _, c := range []int{cmp.Compare(a.uid, b.uid), cmp.Compare(a.organizer, b.organizer),
		cmp.Compare(a.recurrence, b.recurrence), cmp.Compare(a.sequence, b.sequence), cmp.Compare(a.stamp, b.stamp)} {
		if c != 0 {
			return c
		}
	}
	if a.cancel != b.cancel {
		if a.cancel {
			return 1
		}
		return -1
	}
	return cmp.Compare(a.messageID, b.messageID)
}

func (s *Server) scanCalendarHistory(ctx context.Context, user string, ms *mailstore.Store, job *calendarHistoryJob, renew func() error) error {
	var buf bytes.Buffer
	read := func(path string) ([]byte, error) {
		file, e := ms.Open(path)
		if e != nil {
			return nil, e
		}
		defer file.Close()
		buf.Reset()
		if _, e = io.Copy(&buf, io.LimitReader(file, calutil.MaxInvitationMail+1)); e != nil {
			return nil, e
		}
		return buf.Bytes(), nil
	}
	var revisions []historyRevision
	after := ""
	for {
		if err := renew(); err != nil {
			return err
		}
		page, err := s.store.CalendarHistoryPage(ctx, user, after, 100)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			break
		}
		for _, msg := range page {
			if err := renew(); err != nil {
				return err
			}
			after = msg.ID
			if msg.FilePath == "" {
				job.Excluded++
				continue
			}
			raw, e := read(msg.FilePath)
			if e != nil {
				job.Failed++
				continue
			}
			job.Scanned++
			if len(raw) > calutil.MaxInvitationMail {
				job.Oversize++
				continue
			}
			m := calutil.IncomingInvitation(raw)
			if m == nil || m.HistorySource == "" {
				continue
			}
			if m.HistorySource == "yandex" {
				job.Yandex++
			} else {
				job.Exchange++
			}
			revisions = append(revisions, historyRevision{messageID: msg.ID, uid: m.UID, organizer: strings.ToLower(m.Organizer.Email), recurrence: m.RecurrenceID, sequence: m.Sequence, stamp: m.Stamp, cancel: m.Method == "CANCEL"})
		}
		// Yield between pages to live delivery and interactive mail requests.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	slices.SortFunc(revisions, compareHistory)
	for _, ref := range revisions {
		if err := renew(); err != nil {
			return err
		}
		msg, err := s.store.GetMessageByID(ctx, ref.messageID)
		if errors.Is(err, storage.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		mb, err := s.store.GetMailboxByID(ctx, msg.MailboxID)
		if err != nil {
			return err
		}
		if mb.UserID != user || !storage.CalendarMailFolder(mb.Name) || strings.Contains(strings.ToLower(msg.Flags), `\deleted`) {
			continue
		}
		raw, e := read(msg.FilePath)
		if e != nil || len(raw) > calutil.MaxInvitationMail {
			job.Failed++
			continue
		}
		applied, e := s.store.ImportCalendarHistory(ctx, user, raw, s.backgroundOwner)
		if errors.Is(e, storage.ErrJobLease) {
			return e
		}
		if e != nil {
			job.Failed++
			continue
		}
		if applied {
			job.Applied++
		}
	}
	return nil
}
