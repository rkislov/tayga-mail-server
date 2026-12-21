// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tayga/tms/internal/calutil"
	"github.com/tayga/tms/internal/storage"
)

// Only the opaque validator leaves the server. Paths, item IDs and provider
// versions come exclusively from the encrypted snapshot of this subscription.
type remoteReference struct {
	ID, Tag, UID, Instance, Version string
	Locked                          bool
}

func (ref remoteReference) validator(id string) string {
	if ref.ID == "" || ref.Tag == "" || strings.ContainsAny(ref.Tag, "\r\n\x00") {
		return ""
	}
	return fmt.Sprintf(`"%x"`, sha256.Sum256([]byte(id+"\x00"+ref.ID+"\x00"+ref.Tag)))
}

func (src calendarSource) authorize(req *http.Request) {
	if src.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+src.bearer)
	} else if src.Username != "" {
		req.SetBasicAuth(src.Username, src.Password)
	}
}

var errCalendarConflict = errors.New("Событие изменилось. Обновите календарь и повторите правку.")
var errCalendarReadOnly = errors.New("Календарь или событие доступны только для чтения")

func remoteHTTPError(code int) error {
	switch code {
	case 404, 409, 412:
		return errCalendarConflict
	case 403, 405:
		return errCalendarReadOnly
	case 401:
		return errors.New("Внешний календарь отклонил авторизацию")
	default:
		return fmt.Errorf("Ошибка внешнего календаря HTTP %d", code)
	}
}

type calendarChange struct {
	Method, ID, Match string `json:"-"`
	Access            *bool  `json:"-"`
	sent              bool
	Summary, Location string
	Description       *string
	Start, End        time.Time
	AllDay            bool `json:"all_day"`
}

func (s *Server) handleCalendarWrite(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	au, err := s.userFromBearer(r)
	if err != nil {
		w.WriteHeader(401)
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/calendar/subscriptions/"), "/")
	if (len(parts) != 2 && len(parts) != 3) || parts[1] != "events" || !strings.HasPrefix(parts[0], "external-") {
		w.WriteHeader(404)
		return
	}
	if len(parts) == 2 && r.Method != "POST" || len(parts) == 3 && r.Method != "PUT" && r.Method != "DELETE" {
		w.WriteHeader(405)
		return
	}
	raw, ok, err := s.store.GetSetting(r.Context(), subscriptionPrefix+parts[0])
	if err != nil {
		w.WriteHeader(500)
		return
	}
	var sub calendarSubscription
	if !ok || json.Unmarshal([]byte(raw), &sub) != nil || sub.ID != parts[0] || sub.UserID != au.ID {
		w.WriteHeader(404)
		return
	}
	if !sub.Writable || sub.Kind == "ical" {
		w.WriteHeader(403)
		return
	}
	m := calendarChange{Method: r.Method}
	if len(parts) == 3 {
		m.ID = parts[2]
		m.Match = r.Header.Get("If-Match")
		if m.ID == "" || m.Match == "" || m.Match == "*" {
			w.WriteHeader(428)
			return
		}
	}
	if r.Method != "DELETE" {
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		d.DisallowUnknownFields()
		if d.Decode(&m) != nil || d.Decode(new(any)) != io.EOF || strings.TrimSpace(m.Summary) == "" || len(m.Summary) > 4096 || len(m.Location) > 4096 || m.Start.IsZero() || !m.End.After(m.Start) || m.AllDay && (!m.Start.Equal(m.Start.Truncate(24*time.Hour)) || !m.End.Equal(m.End.Truncate(24*time.Hour))) {
			writeJSON(w, 400, map[string]string{"error": "Проверьте название, начало и окончание события"})
			return
		}
		m.Start, m.End = m.Start.UTC(), m.End.UTC()
	}
	saved, err := s.updateConnection(r.Context(), &sub, &m)
	switch {
	case m.sent && (!saved || err != nil || sub.Error != ""):
		// Provider accepted the change. Never prompt for a second create.
		writeJSON(w, 202, map[string]bool{"refresh_pending": true})
	case errors.Is(err, errCalendarConflict):
		writeJSON(w, 412, map[string]string{"error": err.Error()})
	case errors.Is(err, errCalendarReadOnly):
		writeJSON(w, 403, map[string]string{"error": err.Error()})
	case errors.Is(err, errCalendarLogin):
		writeJSON(w, 403, map[string]string{"error": err.Error()})
	case err != nil:
		writeJSON(w, 502, map[string]string{"error": "Не удалось подтвердить изменение. Обновите внешний календарь."})
	case !saved:
		w.WriteHeader(409)
	default:
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}

func (m *calendarChange) apply(ctx context.Context, c calendarConnection, client *http.Client) error {
	ref := c.References[m.ID]
	if m.Method != "POST" && (ref.Locked || ref.Version == "" || ref.Version != m.Match) {
		return errCalendarConflict
	}
	switch c.Kind {
	case "graph":
		return m.graph(ctx, c.calendarSource, client, ref)
	case "exchange":
		return m.exchange(ctx, c.calendarSource, client, ref)
	case "caldav":
		return m.caldav(ctx, c.calendarSource, client, ref)
	}
	return errCalendarReadOnly
}

func davMember(collection, path string) bool {
	prefix := strings.TrimRight(collection, "/") + "/"
	name, ok := strings.CutPrefix(path, prefix)
	return ok && name != "" && !strings.Contains(name, "/") && validDAVPath(path) && validDAVPath(collection)
}

func (m *calendarChange) caldav(ctx context.Context, src calendarSource, client *http.Client, ref remoteReference) error {
	endpoint, err := url.Parse(src.URL)
	if err != nil {
		return errCalendarReadOnly
	}
	collection := endpoint.Path
	if src.Collection != "" {
		collection = src.Collection
	}
	create := m.Method == "POST"
	if create {
		ref.UID = storage.NewID()
		ref.ID = strings.TrimRight(collection, "/") + "/" + ref.UID + ".ics"
	}
	if !davMember(collection, ref.ID) {
		return errCalendarReadOnly
	}
	endpoint.Path, endpoint.RawPath = ref.ID, ""
	// Mirror go-webdav ETag.MarshalText, including quoted tags from Tayga peers.
	tag := strconv.Quote(ref.Tag)
	send := func(method, data string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), strings.NewReader(data))
		if err != nil {
			return nil, err
		}
		src.authorize(req)
		if create {
			req.Header.Set("If-None-Match", "*")
		} else {
			req.Header.Set("If-Match", tag)
		}
		if method == "PUT" {
			req.Header.Set("Content-Type", "text/calendar; charset=utf-8")
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode/100 != 2 {
			resp.Body.Close()
			return nil, remoteHTTPError(resp.StatusCode)
		}
		return resp, nil
	}
	method := "PUT"
	ev := calutil.Event{UID: ref.UID}
	var data string
	if !create {
		resp, err := send("GET", "")
		if err != nil {
			return err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, subscriptionLimit+1))
		resp.Body.Close()
		if err != nil || len(body) > subscriptionLimit || resp.StatusCode != 200 || resp.Header.Get("ETag") != tag {
			return errCalendarConflict
		}
		wire := string(body)
		cal, parsed, err := calutil.DecodeICS(wire)
		if err != nil || parsed.UID != ref.UID {
			return errCalendarConflict
		}
		for _, e := range cal.Events() {
			uid, _ := e.Props.Text("UID")
			if uid != ref.UID || len(e.Props.Values("ATTENDEE")) > 0 || e.Props.Get("ORGANIZER") != nil {
				return errCalendarReadOnly
			}
		}
		if ref.Instance != "" {
			data, _, _, err = calutil.ChangeOccurrence(wire, ref.Instance, calutil.OccurrenceChange{Start: &m.Start, End: &m.End, AllDay: &m.AllDay, Summary: &m.Summary, Location: &m.Location, Description: m.Description, Cancel: m.Method == "DELETE"})
			if err != nil {
				return errCalendarConflict
			}
		} else {
			master := calutil.MasterEvent(cal)
			if master == nil || len(cal.Events()) != 1 || master.Props.Get("RRULE") != nil || master.Props.Get("RDATE") != nil || master.Props.Get("RECURRENCE-ID") != nil {
				return errCalendarReadOnly
			}
			ev = parsed.Event
			ev.Sequence++
			if m.Method == "DELETE" {
				method = "DELETE"
			}
		}
	}
	if method == "PUT" && data == "" {
		ev.Summary, ev.Location, ev.AllDay, ev.Start, ev.End = m.Summary, m.Location, m.AllDay, &m.Start, &m.End
		if m.Description != nil {
			ev.Description = *m.Description
		}
		data, err = calutil.BuildSimpleVEVENT(ev)
		if err != nil {
			return err
		}
	}
	resp, err := send(method, data)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 201 && resp.StatusCode != 204 {
		return errCalendarConflict
	}
	return nil
}
