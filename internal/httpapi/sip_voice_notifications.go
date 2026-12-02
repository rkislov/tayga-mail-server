package httpapi

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/tayga/tms/internal/sipserver"
	"github.com/tayga/tms/internal/storage"
)

func (s *Server) handleSIPVoiceNotifications(w http.ResponseWriter, r *http.Request, admin *storage.User, tenantID, suffix string) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.canAdminTenantSIP(admin, tenantID) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "organization admin required"})
		return
	}
	if s.sip == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "SIP is disabled"})
		return
	}
	ctx := r.Context()
	if suffix == "" {
		var result sipserver.VoiceNotificationView
		var err error
		switch r.Method {
		case http.MethodGet:
			result, err = s.sip.GetVoiceNotifications(ctx, tenantID)
		case http.MethodPut:
			var input struct {
				Revision int64  `json:"revision"`
				Language string `json:"language"`
				Voice    string `json:"voice"`
			}
			if err := decodeMeetingRequest(w, r, &input, 256); err != nil || input.Revision < 0 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid voice notification settings"})
				return
			}
			result, err = s.sip.PutVoiceNotificationProfile(ctx, tenantID, input.Revision, input.Language, input.Voice)
		default:
			w.Header().Set("Allow", "GET, PUT")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		s.writeSIPVoiceNotificationResult(w, result, err)
		return
	}
	language, kind, ok := strings.Cut(strings.TrimPrefix(suffix, "/"), "/")
	if !ok || strings.Contains(kind, "/") {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		qs := r.URL.Query()
		wav, err := s.sip.GetVoiceNotificationAudio(ctx, tenantID, language, qs.Get("voice"), kind, qs.Get("builtin") == "1")
		if err != nil {
			s.writeSIPVoiceNotificationResult(w, sipserver.VoiceNotificationView{}, err)
			return
		}
		w.Header().Set("Content-Type", "audio/wav")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(wav)
	case http.MethodPut, http.MethodDelete:
		revision, err := strconv.ParseInt(strings.Trim(r.Header.Get("If-Match"), `"`), 10, 64)
		if err != nil || revision < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "a voice notification settings revision is required"})
			return
		}
		var audio []byte
		if r.Method == http.MethodPut {
			audio, err = io.ReadAll(http.MaxBytesReader(w, r.Body, sipserver.MaxVoicePromptBytes))
			if err != nil || len(audio) == 0 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "upload a WAV prompt of up to 30 seconds"})
				return
			}
		}
		result, err := s.sip.PutVoiceNotificationAudio(ctx, tenantID, revision, language, kind, audio)
		s.writeSIPVoiceNotificationResult(w, result, err)
	default:
		w.Header().Set("Allow", "GET, PUT, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) writeSIPVoiceNotificationResult(w http.ResponseWriter, result sipserver.VoiceNotificationView, err error) {
	if err == nil {
		writeJSON(w, http.StatusOK, result)
		return
	}
	code, message := http.StatusInternalServerError, "cannot access SIP voice notifications"
	switch {
	case errors.Is(err, storage.ErrNotFound):
		code, message = http.StatusNotFound, "voice notification not found"
	case errors.Is(err, storage.ErrSIPRoutingConflict):
		code, message = http.StatusConflict, err.Error()
	case errors.Is(err, sipserver.ErrSIPRoutingInvalid):
		code, message = http.StatusBadRequest, err.Error()
	default:
		s.log.Warn("SIP voice notification administration failed", "error", err)
	}
	writeJSON(w, code, map[string]string{"error": message})
}
