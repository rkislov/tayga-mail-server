package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/tayga/tms/internal/backup/center"
)

func (s *Server) SetBackupCenter(c *center.Center) { s.backupCenter = c }

func (s *Server) handleBackupCenter(w http.ResponseWriter, r *http.Request) {
	admin, ok := s.requireGlobalAdmin(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	const base = "/api/v1/admin/backups"
	fail := func(status int, code string) { writeJSON(w, status, map[string]string{"error": code}) }
	service := s.backupCenter
	if service == nil {
		fail(http.StatusServiceUnavailable, "backup_unavailable")
		return
	}
	var data any
	var e error
	status := http.StatusAccepted
	decode := func(v any) bool {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if dec.Decode(v) != nil || dec.Decode(new(any)) != io.EOF {
			fail(http.StatusBadRequest, "invalid_backup_request")
			return false
		}
		return true
	}
	ctx := r.Context()
	switch {
	case r.URL.Path == base && r.Method == http.MethodGet:
		status = http.StatusOK
		data, e = service.Status(ctx)
	case r.URL.Path == base+"/schedule" && r.Method == http.MethodPut:
		var body center.Schedule
		if !decode(&body) {
			return
		}
		status = http.StatusOK
		e = service.SetSchedule(ctx, body)
	case r.URL.Path == base+"/run" && r.Method == http.MethodPost:
		var body struct {
			Target string `json:"target"`
		}
		if !decode(&body) {
			return
		}
		e = service.Create(ctx, body.Target)
	case r.URL.Path == base+"/verify" && r.Method == http.MethodPost:
		var body struct {
			ID string `json:"id"`
		}
		if !decode(&body) {
			return
		}
		e = service.Verify(ctx, body.ID)
	default:
		fail(http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	switch {
	case e == nil:
		if data == nil {
			s.log.Info("backup control", "actor_id", admin.ID, "operation", r.URL.Path)
			data = map[string]bool{"ok": true}
		}
		writeJSON(w, status, data)
	case errors.Is(e, center.ErrInvalid):
		fail(http.StatusBadRequest, "invalid_backup_request")
	case errors.Is(e, center.ErrBusy):
		fail(http.StatusConflict, "backup_running")
	case errors.Is(e, center.ErrUnavailable):
		fail(http.StatusServiceUnavailable, "backup_unavailable")
	default:
		fail(http.StatusInternalServerError, "backup_state_error")
	}
}
