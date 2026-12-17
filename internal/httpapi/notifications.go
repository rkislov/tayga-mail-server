package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/notify"
)

func (s *Server) SetNotify(h *notify.Hub) {
	s.notify = h
}

func (s *Server) userFromBearerOrQuery(r *http.Request) (*authUser, error) {
	au, err := s.userFromBearer(r)
	if err == nil && au != nil {
		return au, nil
	}
	if tok := r.URL.Query().Get("access_token"); tok != "" {
		u, err2 := s.authn.AuthenticateToken(r.Context(), "", tok)
		if err2 == nil {
			return &authUser{ID: u.ID, Email: u.Email}, nil
		}
		return nil, err2
	}
	if err == nil {
		err = auth.ErrInvalidToken
	}
	return nil, err
}

func (s *Server) handleNotifications(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	au, err := s.userFromBearerOrQuery(r)
	if err != nil || au == nil {
		writeAuthError(w, err)
		return
	}
	path := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/notifications"), "/")
	if path == "stream" {
		u, err := s.store.GetUserByID(r.Context(), au.ID)
		if err != nil || s.authn.CheckDirectory(r.Context(), u) != nil {
			writeAuthError(w, auth.ErrInvalidToken)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		defer s.authn.TrackRequest(u, "Notifications", requestIP(r), r.UserAgent(), u.ID, cancel)()
		s.handleNotificationStream(w, r.WithContext(ctx), au)
		return
	}
	if path != "" || r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit < 1 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	if s.notificationJournal != nil {
		s.recentJournalNotifications(w, r, au.ID, limit)
		return
	}
	evs := []notify.Event{}
	if s.notify != nil {
		evs = s.notify.Recent(au.ID, limit)
	}
	s.fileMu.Lock()
	received, err := s.recentFileRequestNotifications(au.ID, limit)
	if err == nil {
		spaces, e := s.store.ListFileSpaces(r.Context(), au.ID)
		if e != nil {
			err = e
		} else {
			for _, space := range spaces {
				if space.Rights != "manage" {
					continue
				}
				events, e := s.recentFileRequestNotifications(space.ID, limit)
				if e != nil {
					err = e
					break
				}
				received = append(received, events...)
			}
		}
	}
	s.fileMu.Unlock()
	if err != nil {
		fileError(w, err)
		return
	}
	// Standalone installations keep ordinary notices in the in-memory ring.
	// Recover committed health notifications after a restart as well.
	if s.reliabilitySnapshot != nil {
		if u, err := s.store.GetUserByID(r.Context(), au.ID); err == nil && s.isGlobalAdminUser(u) {
			rows, err := s.store.ListUserNotifications(r.Context(), au.ID, -1, limit)
			if err != nil {
				http.Error(w, "notification journal unavailable", http.StatusServiceUnavailable)
				return
			}
			for _, row := range rows {
				var ev notify.Event
				if strings.HasPrefix(row.EventID, "health-") && json.Unmarshal([]byte(row.Payload), &ev) == nil {
					received = append(received, ev)
				}
			}
		}
	}
	seen := map[string]bool{}
	for _, e := range evs {
		seen[e.ID] = true
	}
	for _, e := range received {
		if !seen[e.ID] {
			evs = append(evs, e)
		}
	}
	sort.Slice(evs, func(i, j int) bool { return evs[i].CreatedAt.Before(evs[j].CreatedAt) })
	if len(evs) > limit {
		evs = evs[len(evs)-limit:]
	}
	if evs == nil {
		evs = []notify.Event{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": evs})
}

func (s *Server) handleNotificationStream(w http.ResponseWriter, r *http.Request, au *authUser) {
	if s.notificationJournal != nil {
		s.journalNotificationStream(w, r, au)
		return
	}
	if s.notify == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "notifications unavailable"})
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "stream unsupported"})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ch, unsub := s.notify.Subscribe(au.ID)
	defer unsub()

	_, _ = fmt.Fprintf(w, "event: ready\ndata: {\"user_id\":%q}\n\n", au.ID)
	flusher.Flush()

	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		case ev, ok := <-ch:
			if !ok {
				return
			}
			b, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "event: notify\ndata: %s\n\n", b)
			flusher.Flush()
		}
	}
}
