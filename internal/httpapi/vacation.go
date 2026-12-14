package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/tayga/tms/internal/storage"
)

type vacationForm struct {
	Enabled bool   `json:"enabled"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
	Start   string `json:"start"`
	End     string `json:"end"`
}

func (s *Server) handleVacation(w http.ResponseWriter, r *http.Request) {
	au, err := s.userFromBearer(r)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPut {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	settings, err := s.store.GetVacation(r.Context(), au.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not load automatic reply"})
		return
	}
	if r.Method == http.MethodPut {
		var req vacationForm
		err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10)).Decode(&req)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid automatic reply request"})
			return
		}
		if err = req.apply(&settings); err == nil {
			err = s.store.SaveVacation(r.Context(), au.ID, settings)
		}
		if errors.Is(err, storage.ErrInvalidVacation) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid automatic reply text or period"})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save automatic reply"})
			return
		}
	}
	out := vacationForm{
		Enabled: settings.State != storage.VacationDisabled,
		Subject: settings.Subject, Body: settings.InternalReply,
	}
	if !settings.Start.IsZero() {
		out.Start = settings.Start.Format(time.RFC3339Nano)
		out.End = settings.End.Format(time.RFC3339Nano)
	}
	writeJSON(w, http.StatusOK, out)
}

func (f vacationForm) apply(settings *storage.VacationSettings) error {
	settings.State = storage.VacationDisabled
	if f.Enabled {
		if strings.TrimSpace(f.Body) == "" && strings.TrimSpace(settings.ExternalReply) == "" {
			return storage.ErrInvalidVacation
		}
		settings.State = storage.VacationEnabled
	}
	settings.Subject, settings.InternalReply = f.Subject, f.Body
	settings.Start, settings.End = time.Time{}, time.Time{}
	if f.Start != "" || f.End != "" {
		var err error
		settings.Start, err = time.Parse(time.RFC3339Nano, f.Start)
		if err != nil {
			return storage.ErrInvalidVacation
		}
		settings.End, err = time.Parse(time.RFC3339Nano, f.End)
		if err != nil || !settings.Start.Before(settings.End) {
			return storage.ErrInvalidVacation
		}
		if f.Enabled {
			settings.State = storage.VacationScheduled
		}
	}
	return nil
}
