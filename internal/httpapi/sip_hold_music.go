package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/tayga/tms/internal/sipserver"
)

func (s *Server) handleSIPHoldMusic(w http.ResponseWriter, r *http.Request, target sipserver.HoldMusicTarget, audio bool) {
	w.Header().Set("Cache-Control", "no-store")
	if s.sip == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "SIP is disabled"})
		return
	}
	ctx := r.Context()
	if r.Method == http.MethodGet && audio {
		wav, err := s.sip.HoldMusicAudio(ctx, target, r.URL.Query().Get("track"))
		if err != nil {
			s.writeSIPSettingsResult(w, nil, err)
			return
		}
		w.Header().Set("Content-Type", "audio/wav")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(wav)
		return
	}
	var result sipserver.HoldMusicView
	var err error
	switch {
	case r.Method == http.MethodGet:
		result, err = s.sip.GetHoldMusic(ctx, target)
	case r.Method == http.MethodPut && audio:
		revision, err := strconv.ParseInt(r.URL.Query().Get("revision"), 10, 64)
		if err != nil || revision < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid SIP settings revision"})
			return
		}
		wav, err := io.ReadAll(http.MaxBytesReader(w, r.Body, sipserver.MaxHoldMusicBytes))
		if err != nil {
			var limit *http.MaxBytesError
			status := http.StatusBadRequest
			if errors.As(err, &limit) {
				status = http.StatusRequestEntityTooLarge
			}
			writeJSON(w, status, map[string]string{"error": "invalid SIP hold music upload"})
			return
		}
		result, err := s.sip.UploadHoldMusic(ctx, target, revision, wav)
		s.writeSIPSettingsResult(w, result, err)
		return
	case r.Method == http.MethodPut:
		var input struct {
			Revision     int64  `json:"revision"`
			Track        string `json:"track"`
			AnnounceWait *bool  `json:"announce_wait,omitempty"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil || input.Revision < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid SIP hold music settings"})
			return
		}
		result, err = s.sip.SetHoldMusic(ctx, target, input.Revision, input.Track, input.AnnounceWait)
	default:
		w.Header().Set("Allow", "GET, PUT")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	s.writeSIPSettingsResult(w, result, err)
}
