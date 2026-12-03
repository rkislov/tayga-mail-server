package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/calutil"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/meetings"
)

func TestCalendarCreatesTaygaVideoMeeting(t *testing.T) {
	f := newFileFixture(t)
	st := f.s.store
	ctx := t.Context()
	f.s.cfg.VKS = config.VKSConfig{Enabled: true, Provider: "tayga_sfu"}
	f.s.SetMeetings(&meetings.Service{})
	cal, err := st.EnsureCalendar(ctx, f.users[0], "default", "Calendar")
	if err != nil {
		t.Fatal(err)
	}
	endpoint := "/api/v1/calendar/calendars/" + cal.ID + "/events"
	payload := `{"uid":"tayga-video-test","summary":"Architecture meeting","location":"Conference room","description":"Agenda",
		"start":"2026-12-10T12:00:00Z","end":"2026-12-10T13:00:00Z",
		"create_video_meeting":true,"attendees":[{"email":"reader@example.com"}],
		"recurrence":{"frequency":"WEEKLY","interval":1,"count":3}}`
	f.call(0, http.MethodGet, "/api/v1/me", "", http.StatusOK)
	created := f.call(0, http.MethodPost, endpoint, payload, http.StatusOK)
	var result struct {
		ID  string `json:"id"`
		URL string `json:"video_meeting_url"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	link, err := url.Parse(result.URL)
	if err != nil || link.Scheme != "https" || link.Host != "files.example.com" || link.Query().Get("app") != "vks" {
		t.Fatalf("unexpected video link %q", result.URL)
	}
	room := link.Query().Get("room")
	if !strings.HasPrefix(room, "tms-") || len(room) != 36 {
		t.Fatalf("unexpected room %q", room)
	}
	event, err := st.GetCalendarObjectByID(ctx, result.ID)
	if err != nil {
		t.Fatal(err)
	}
	parsed, _ := calutil.ParseICS(event.Data)
	if parsed.VideoMeetingURL != result.URL || parsed.Location != "Conference room" || parsed.Description != "Agenda" {
		t.Fatalf("unexpected saved event: %+v", parsed.Event)
	}
	copies, err := st.ListCalendars(ctx, f.users[1])
	if err != nil || len(copies) != 1 {
		t.Fatalf("recipient calendars: %v, %v", copies, err)
	}
	accepted, err := st.GetCalendarObjectByUID(ctx, copies[0].ID, "tayga-video-test")
	if err != nil {
		t.Fatal(err)
	}
	copyResponse := f.call(1, http.MethodGet, "/api/v1/calendar/events/"+accepted.ID, "", http.StatusOK)
	if !strings.Contains(copyResponse.Body.String(), "video_meeting_url") || !strings.Contains(copyResponse.Body.String(), room) {
		t.Fatal("invited calendar did not receive the conference link")
	}
	job, err := st.ClaimCalendarDelivery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := mail.ReadMessage(bytes.NewReader(job.Data))
	if err != nil {
		t.Fatal(err)
	}
	_, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	parts := multipart.NewReader(msg.Body, params["boundary"])
	plain := false
	for {
		part, err := parts.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(part)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(part.Header.Get("Content-Type"), "text/plain") && bytes.Contains(body, []byte(result.URL)) {
			plain = true
		}
	}
	if !plain {
		t.Fatal("email invitation did not include the join link in plain text")
	}

	join := "/api/v1/vks/join/" + room
	f.call(0, http.MethodPost, join, "", http.StatusOK)
	f.call(1, http.MethodPost, join, "", http.StatusOK)
	f.call(2, http.MethodPost, join, "", http.StatusNotFound)
	if list := f.call(1, http.MethodGet, "/api/v1/vks/meetings", "", http.StatusOK); !strings.Contains(list.Body.String(), room) {
		t.Fatal("invited user did not see the room on the meetings page")
	}
	f.call(0, http.MethodPost, endpoint, payload, http.StatusConflict)
	owner, err := st.GetUserByID(ctx, f.users[0])
	if err != nil {
		t.Fatal(err)
	}
	bound, err := st.ListCalendarVideoMeetings(ctx, owner)
	if err != nil || len(bound) != 1 {
		t.Fatalf("retry created another room: %v, %v", bound, err)
	}
	f.call(0, http.MethodPut, endpoint, fmt.Sprintf(`{"id":%q,"etag":%q,"summary":"Review",
		"location":"Conference room","description":"Updated agenda","start":"2026-12-10T12:00:00Z","end":"2026-12-10T13:00:00Z",
		"attendees":[{"email":"editor@example.com"}]}`, event.ID, event.ETag), http.StatusOK)
	f.call(1, http.MethodPost, join, "", http.StatusNotFound)
	f.call(2, http.MethodPost, join, "", http.StatusOK)
	updated, err := st.GetCalendarObjectByID(ctx, result.ID)
	if err != nil {
		t.Fatal(err)
	}
	reparsed, _ := calutil.ParseICS(updated.Data)
	if reparsed.VideoMeetingURL != result.URL {
		t.Fatal("editing the event changed the conference link")
	}
	f.call(0, http.MethodDelete, "/api/v1/calendar/events/"+event.ID, "", http.StatusOK)
	f.call(2, http.MethodPost, join, "", http.StatusNotFound)
}

func TestCalendarRejectsVideoMeetingWhenSFUUnavailable(t *testing.T) {
	f := newFileFixture(t)
	st := f.s.store
	cal, err := st.EnsureCalendar(t.Context(), f.users[0], "default", "Calendar")
	if err != nil {
		t.Fatal(err)
	}
	f.call(0, http.MethodPost, "/api/v1/calendar/calendars/"+cal.ID+"/events", `{"summary":"Video",
		"start":"2026-12-10T12:00:00Z","end":"2026-12-10T13:00:00Z","create_video_meeting":true}`, http.StatusForbidden)
	objects, err := st.ListCalendarObjects(t.Context(), cal.ID)
	if err != nil || len(objects) != 0 {
		t.Fatalf("event persisted despite failed conference creation: %v, %v", objects, err)
	}
}
