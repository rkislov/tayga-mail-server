// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/tayga/tms/internal/mailsearch"
	"github.com/tayga/tms/internal/storage"
)

func (s *Server) validateScheduledMail(ctx context.Context, id string) error {
	job, err := s.store.GetScheduledMail(ctx, id)
	if err != nil {
		return err
	}
	actor, err := s.store.GetUserByID(ctx, job.UserID)
	if err != nil {
		return err
	}
	if !actor.Enabled {
		return storage.ErrUnauthorized
	}
	owner, err := storage.AuthorizeMailSender(ctx, s.store, job.UserID, job.Sender, job.SenderMode)
	if err != nil {
		return err
	}
	if owner.ID != job.SenderUserID {
		return storage.ErrUnauthorized
	}
	return nil
}

func (s *Server) mailScheduledList(w http.ResponseWriter, r *http.Request, u *authUser) {
	jobs, err := s.store.ListScheduledMail(r.Context(), u.ID)
	if err != nil {
		scheduleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": jobs})
}

func (s *Server) mailScheduledCancel(w http.ResponseWriter, r *http.Request, u *authUser, id string) {
	if err := s.store.CancelScheduledMail(r.Context(), u.ID, id); err != nil {
		scheduleError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) mailSnooze(w http.ResponseWriter, r *http.Request, u *authUser, id string) {
	if r.Method == http.MethodDelete {
		if err := s.store.WakeSnoozedMail(r.Context(), u.ID, id); err != nil {
			scheduleError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var req struct {
		Until time.Time `json:"until"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil || !req.Until.After(time.Now()) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "return time must be in the future"})
		return
	}
	msg, old, code := s.messageOwned(r, u, id)
	if code != 0 {
		writeJSON(w, code, map[string]string{"error": http.StatusText(code)})
		return
	}
	if old.UserID != u.ID || (old.Name != "INBOX" && old.Name != storage.SnoozedMailbox) {
		scheduleError(w, storage.ErrUnauthorized)
		return
	}
	path, err := s.ms.EnsureFolder(u.Email, storage.SnoozedMailbox)
	if err != nil {
		scheduleError(w, err)
		return
	}
	folder, err := s.store.EnsureMailbox(r.Context(), u.ID, storage.SnoozedMailbox, path)
	if err != nil {
		scheduleError(w, err)
		return
	}
	if err := s.store.SnoozeMail(r.Context(), u.ID, msg.ID, folder.ID, req.Until); err != nil {
		scheduleError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": msg.ID, "mailbox_id": folder.ID, "until": req.Until.UTC()})
}

func scheduleError(w http.ResponseWriter, err error) {
	code := http.StatusServiceUnavailable
	switch {
	case errors.Is(err, storage.ErrUnauthorized):
		code = http.StatusForbidden
	case errors.Is(err, storage.ErrNotFound):
		code = http.StatusNotFound
	case errors.Is(err, storage.ErrJobLease):
		code = http.StatusConflict
	}
	writeJSON(w, code, map[string]string{"error": http.StatusText(code)})
}

func (s *Server) drainSnoozedMail(ctx context.Context) error {
	moved, err := s.store.WakeDueMail(ctx, 100)
	if s.notify != nil {
		for _, m := range moved {
			s.notify.PublishMail(m.UserID, "INBOX", mailsearch.DecodeHeader(m.Subject), mailsearch.DecodeHeader(m.From))
		}
	}
	return err
}
