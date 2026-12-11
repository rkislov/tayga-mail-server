package httpapi

import (
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/tayga/tms/internal/avatar"
)

func (s *Server) handleAvatar(w http.ResponseWriter, r *http.Request) {
	au, err := s.userFromBearer(r)
	if err != nil {
		writeJSON(w, 401, map[string]string{"error": "unauthorized"})
		return
	}
	id := au.ID
	if email := r.URL.Query().Get("email"); email != "" {
		if r.Method != http.MethodGet {
			writeJSON(w, 403, map[string]string{"error": "owner required"})
			return
		}
		other, err := s.store.GetUserByEmail(r.Context(), strings.ToLower(strings.TrimSpace(email)))
		if err != nil {
			writeJSON(w, 404, map[string]string{"error": "avatar not found"})
			return
		}
		me, err := s.store.GetUserByID(r.Context(), au.ID)
		if err != nil || me.TenantID != other.TenantID {
			writeJSON(w, 404, map[string]string{"error": "avatar not found"})
			return
		}
		id = other.ID
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	switch r.Method {
	case http.MethodGet:
		value, err := avatar.Get(r.Context(), s.store, id)
		if err != nil || value.Data == "" {
			writeJSON(w, 404, map[string]string{"error": "avatar not found"})
			return
		}
		raw, err := base64.StdEncoding.DecodeString(value.Data)
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "invalid avatar"})
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Write(raw)
	case http.MethodPut:
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, avatar.MaxBytes))
		if err != nil {
			var limit *http.MaxBytesError
			if errors.As(err, &limit) {
				writeJSON(w, 413, map[string]string{"error": "avatar exceeds 12 MiB"})
				return
			}
			writeJSON(w, 400, map[string]string{"error": "cannot read avatar"})
			return
		}
		value, err := avatar.Normalize(raw)
		switch err {
		case avatar.ErrFormat, avatar.ErrDimensions, avatar.ErrImage:
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		case nil:
		default:
			writeJSON(w, 500, map[string]string{"error": "cannot encode image"})
			return
		}
		if err = avatar.Save(r.Context(), s.store, id, value); err != nil {
			writeJSON(w, 500, map[string]string{"error": "cannot save avatar"})
			return
		}
		writeJSON(w, 200, map[string]string{"hash": value.Hash})
	case http.MethodDelete:
		if err = avatar.Save(r.Context(), s.store, id, avatar.Image{}); err != nil {
			writeJSON(w, 500, map[string]string{"error": "cannot remove avatar"})
			return
		}
		writeJSON(w, 200, map[string]string{"status": "deleted"})
	default:
		writeJSON(w, 405, map[string]string{"error": "method not allowed"})
	}
}
