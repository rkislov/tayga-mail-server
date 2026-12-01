package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/tayga/tms/internal/notify"
)

func (s *Server) SetNotificationJournal(j *notify.Journal) { s.notificationJournal = j }

func (s *Server) recentJournalNotifications(w http.ResponseWriter, r *http.Request, user string, limit int) {
	rows, err := s.notificationJournal.Store.ListUserNotifications(r.Context(), user, -1, limit)
	if err != nil {
		http.Error(w, "notification journal unavailable", 503)
		return
	}
	events := []notify.Event{}
	for _, row := range rows {
		var ev notify.Event
		if json.Unmarshal([]byte(row.Payload), &ev) != nil {
			http.Error(w, "invalid notification journal", 503)
			return
		}
		events = append(events, ev)
	}
	writeJSON(w, 200, map[string]any{"events": events})
}

func (s *Server) journalNotificationStream(w http.ResponseWriter, r *http.Request, au *authUser) {
	var after int64
	raw := r.Header.Get("Last-Event-ID")
	if raw == "" {
		raw = r.URL.Query().Get("last_event_id")
	}
	if raw != "" {
		var err error
		after, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || after < 0 {
			http.Error(w, "invalid notification cursor", 400)
			return
		}
	}
	if s.notify == nil {
		http.Error(w, "notification journal unavailable", 503)
		return
	}
	_, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "stream unsupported", 500)
		return
	}
	ch, unsubscribe := s.notify.Subscribe(au.ID)
	defer unsubscribe()
	latest, err := s.notificationJournal.Store.ListUserNotifications(r.Context(), au.ID, -1, 1)
	if err != nil {
		http.Error(w, "notification journal unavailable", 503)
		return
	}
	var head int64
	if len(latest) > 0 {
		head = latest[0].Sequence
	}
	reset := after > head
	if raw == "" {
		after = head
	} else if reset {
		after = 0
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	write := func(text string) bool {
		controller := http.NewResponseController(w)
		_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
		defer controller.SetWriteDeadline(time.Time{})
		_, err := fmt.Fprint(w, text)
		if err != nil {
			return false
		}
		return controller.Flush() == nil
	}
	// Publish the baseline cursor even when there is no new event before a bus
	// interruption. Native EventSource supplies it on the next connection.
	if !write(fmt.Sprintf("id: %d\nevent: ready\ndata: {\"user_id\":%q}\n\n", after, au.ID)) {
		return
	}
	if reset && !write("event: reset\ndata: {\"reason\":\"cursor_reset\"}\n\n") {
		return
	}
	drain := func() bool {
		principal, err := s.userFromBearerOrQuery(r)
		if err != nil || principal == nil || principal.ID != au.ID {
			return false
		}
		for {
			query, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			rows, err := s.notificationJournal.Store.ListUserNotifications(query, au.ID, after, 100)
			cancel()
			if err != nil {
				return false
			}
			for _, row := range rows {
				if row.Sequence > after+1 {
					if !write("event: reset\ndata: {\"reason\":\"history_truncated\"}\n\n") {
						return false
					}
				}
				var ev notify.Event
				if json.Unmarshal([]byte(row.Payload), &ev) != nil {
					return false
				}
				data, _ := json.Marshal(ev)
				if !write(fmt.Sprintf("id: %d\nevent: notify\ndata: %s\n\n", row.Sequence, data)) {
					return false
				}
				after = row.Sequence
			}
			if len(rows) < 100 {
				return true
			}
		}
	}
	if !drain() {
		return
	}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case _, ok := <-ch:
			if !ok || !drain() {
				return
			}
		case <-ticker.C:
			if !drain() || !write(": ping\n\n") {
				return
			}
		}
	}
}
