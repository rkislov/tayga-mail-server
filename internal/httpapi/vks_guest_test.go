package httpapi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"image"
	"image/png"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/meetings"
)

func testCalendarGuestMedia(t *testing.T) *meetings.Service {
	t.Helper()
	t.Setenv("TAYGA_CALENDAR_GUEST_TEST_MEDIA", "guest-test-token-at-least-thirty-two-characters")
	node := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			writeJSON(w, http.StatusOK, map[string]string{"sdp": "test answer"})
		} else {
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(node.Close)
	ca := filepath.Join(t.TempDir(), "node.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: node.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	service, err := meetings.Start(t.Context(), config.MeetingsConfig{
		MediaTokenEnv: "TAYGA_CALENDAR_GUEST_TEST_MEDIA",
		MediaCAFile:   ca,
		Nodes:         []config.MeetingNodeConfig{{URL: node.URL, Capacity: 20}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	return service
}

func TestCalendarVideoGuestInvitation(t *testing.T) {
	f := newFileFixture(t)
	ctx := t.Context()
	f.s.cfg.VKS = config.VKSConfig{Enabled: true, Provider: "tayga_sfu"}
	service := testCalendarGuestMedia(t)
	f.s.SetMeetings(service)
	owner, err := f.s.store.GetUserByID(ctx, f.users[0])
	if err != nil {
		t.Fatal(err)
	}
	var logoBytes bytes.Buffer
	if err := png.Encode(&logoBytes, image.NewRGBA(image.Rect(0, 0, 20, 10))); err != nil {
		t.Fatal(err)
	}
	logo := "data:image/png;base64," + base64.StdEncoding.EncodeToString(logoBytes.Bytes())
	brand, err := json.Marshal(brandingConfig{Enabled: true, Image: logo, MeetingWatermark: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.store.PutSetting(ctx, "branding.tenants."+owner.TenantID, string(brand)); err != nil {
		t.Fatal(err)
	}
	cal, err := f.s.store.EnsureCalendar(ctx, f.users[0], "default", "Calendar")
	if err != nil {
		t.Fatal(err)
	}
	endpoint := "/api/v1/calendar/calendars/" + cal.ID + "/events"
	start := time.Now().UTC().Add(5 * time.Minute).Format(time.RFC3339)
	end := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	type calendarLink struct {
		ID  string `json:"id"`
		URL string `json:"video_meeting_url"`
	}
	calendarResult := func(body []byte) calendarLink {
		t.Helper()
		var result calendarLink
		if err := json.Unmarshal(body, &result); err != nil || result.ID == "" || result.URL == "" {
			t.Fatalf("missing calendar link: %v", err)
		}
		return result
	}
	create := fmt.Sprintf(`{"summary":"Customer demonstration","start":%q,"end":%q,"create_video_meeting":true,
		"allow_video_guests":true,"attendees":[{"email":"client@external.invalid"}]}`, start, end)
	created := calendarResult(f.call(0, http.MethodPost, endpoint, create, http.StatusOK).Body.Bytes())
	link, err := url.Parse(created.URL)
	if err != nil || link.Scheme != "https" || link.Host != "files.example.com" || link.Path != "/meeting" {
		t.Fatal("invalid guest landing page")
	}
	room := link.Query().Get("room")
	invite, ok := strings.CutPrefix(link.Fragment, "guest=")
	if _, valid := calendarMeetingID(room); !ok || !valid || !isCalendarGuestSecret(invite) || link.Query().Has("guest") {
		t.Fatal("expected an invitation credential in the fragment only")
	}
	bound, err := f.s.store.GetCalendarVideoMeeting(ctx, room)
	if err != nil || bound.GuestTokenHash == invite || bound.GuestTokenHash != calendarGuestHash("invite", invite) {
		t.Fatal("guest credential was not stored as a hash")
	}
	job, err := f.s.store.ClaimCalendarDelivery(ctx)
	if err != nil {
		t.Fatal(err)
	}
	message, err := mail.ReadMessage(bytes.NewReader(job.Data))
	if err != nil || !strings.Contains(message.Header.Get("To"), "client@external.invalid") {
		t.Fatal("no invitation for the external recipient")
	}
	_, params, err := mime.ParseMediaType(message.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	mimeReader := multipart.NewReader(message.Body, params["boundary"])
	plain, err := mimeReader.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	var text bytes.Buffer
	if _, err := text.ReadFrom(plain); err != nil || !strings.Contains(text.String(), created.URL) {
		t.Fatal("external invitation does not contain the guest link")
	}

	f.call(-1, http.MethodGet, link.RequestURI(), "", http.StatusOK)
	f.call(-1, http.MethodGet, "/api/v1/me", "", http.StatusUnauthorized, "X-Tayga-Guest-Invite", invite)
	path := calendarGuestPath + room
	f.call(-1, http.MethodGet, path, "", http.StatusNotFound)
	preview := f.call(-1, http.MethodGet, path, "", http.StatusOK, "X-Tayga-Guest-Invite", invite)
	if bytes.Contains(preview.Body.Bytes(), []byte("watermark")) {
		t.Fatal("guest received branding before admission")
	}
	opaque := func(value byte) string { return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{value}, 32)) }
	guest := func(method, path, body string, status int, secret string) []byte {
		t.Helper()
		return f.call(-1, method, path, body, status, "X-Tayga-Guest-Invite", invite, "X-Tayga-Guest-Session", secret).Body.Bytes()
	}
	first, second := opaque(7), opaque(9)
	guest(http.MethodPost, path+"/join", "", http.StatusForbidden, first)
	guest(http.MethodPost, path+"/waiting", `{"name":" "}`, http.StatusBadRequest, first)
	waiting := guest(http.MethodPost, path+"/waiting", `{"name":"External Client"}`, http.StatusOK, first)
	if !bytes.Contains(waiting, []byte(`"status":"waiting"`)) {
		t.Fatal("guest did not enter the waiting room")
	}
	guest(http.MethodGet, path+"/waiting", "", http.StatusNotFound, second)
	guest(http.MethodPost, path+"/join", "", http.StatusForbidden, first)
	guest(http.MethodPost, path+"/waiting", `{"name":"Another Client"}`, http.StatusOK, second)

	hostURL := "/api/v1/vks/sfu/" + room
	var host sfuJoinResponse
	hostJoin := f.call(0, http.MethodPost, hostURL+"/join", "", http.StatusCreated).Body.Bytes()
	if err := json.Unmarshal(hostJoin, &host); err != nil || !host.CanModerateGuests {
		t.Fatalf("organizer cannot moderate the waiting room: %v", err)
	}
	if host.Watermark != logo {
		t.Fatal("organizer did not inherit the tenant watermark")
	}
	hostParticipant := hostURL + "/participants/" + host.Session
	f.call(0, http.MethodPost, hostParticipant+"/offer", `{"sdp":"test offer"}`, http.StatusOK)
	var state meetings.State
	hostState := f.call(0, http.MethodPost, hostParticipant+"/state", "{}", http.StatusOK).Body.Bytes()
	if err := json.Unmarshal(hostState, &state); err != nil || len(state.Participants) != 1 || len(state.WaitingGuests) != 2 {
		t.Fatalf("unexpected organizer state: %+v %v", state, err)
	}
	admit := hostURL + "/waiting/" + state.WaitingGuests[0].ID
	decline := hostURL + "/waiting/" + state.WaitingGuests[1].ID
	f.call(1, http.MethodPost, admit, `{"decision":"admitted"}`, http.StatusNotFound)
	f.call(0, http.MethodPost, decline, `{"decision":"declined"}`, http.StatusNoContent)
	status := guest(http.MethodGet, path+"/waiting", "", http.StatusOK, second)
	if !bytes.Contains(status, []byte(`"status":"declined"`)) {
		t.Fatal("guest did not receive the decision")
	}
	guest(http.MethodPost, path+"/join", "", http.StatusForbidden, second)
	f.call(0, http.MethodPost, admit, `{"decision":"admitted"}`, http.StatusNoContent)

	var joined sfuJoinResponse
	raw := guest(http.MethodPost, path+"/join", `{"name":"Changed Name"}`, http.StatusCreated, first)
	if err := json.Unmarshal(raw, &joined); err != nil || joined.Session == "" || joined.Room.Capacity != 20 || joined.CanModerateGuests {
		t.Fatalf("guest did not join after approval: %v", err)
	}
	if joined.Watermark != host.Watermark {
		t.Fatal("admitted guest did not receive the organizer's watermark")
	}
	participant := path + "/participants/" + joined.Session
	guest(http.MethodPost, participant+"/offer", `{"sdp":"test offer"}`, http.StatusOK, first)
	guestState := guest(http.MethodPost, participant+"/state", "{}", http.StatusOK, first)
	if !bytes.Contains(guestState, []byte("External Client")) || bytes.Contains(guestState, []byte("Changed Name")) ||
		bytes.Contains(guestState, []byte("waiting_guests")) {
		t.Fatal("approved identity changed or guest could read the lobby")
	}
	guest(http.MethodDelete, participant, "", http.StatusNotFound, second)
	guest(http.MethodDelete, participant, "", http.StatusNoContent, first)
	guest(http.MethodPost, path+"/join", "", http.StatusForbidden, first)

	edit := func(enabled bool) calendarLink {
		t.Helper()
		event, err := f.s.store.GetCalendarObjectByID(ctx, created.ID)
		if err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf(`{"id":%q,"etag":%q,"summary":"Customer demonstration","start":%q,"end":%q,
			"allow_video_guests":%t,"attendees":[{"email":"client@external.invalid"}]}`, event.ID, event.ETag, start, end, enabled)
		return calendarResult(f.call(0, http.MethodPut, endpoint, body, http.StatusOK).Body.Bytes())
	}
	internal := edit(false)
	if strings.Contains(internal.URL, "#guest=") || !strings.Contains(internal.URL, room) {
		t.Fatal("disabling guests should keep the internal room")
	}
	guest(http.MethodPost, path+"/join", `{"name":"External Client"}`, http.StatusNotFound, first)
	updatedDetail := f.call(0, http.MethodGet, "/api/v1/calendar/events/"+created.ID, "", http.StatusOK).Body.Bytes()
	if !bytes.Contains(updatedDetail, []byte(`"video_guests_allowed":false`)) || calendarResult(updatedDetail).URL != internal.URL {
		t.Fatal("calendar did not expose the new guest setting and internal link to the organizer")
	}
	f.call(0, http.MethodPost, "/api/v1/vks/join/"+room, "", http.StatusOK)
	again := edit(true)
	reissued, err := url.Parse(again.URL)
	if err != nil || reissued.Query().Get("room") != room || reissued.Fragment == link.Fragment {
		t.Fatal("restoring guest access did not rotate the invitation for the same room")
	}
	guest(http.MethodPost, path+"/join", `{"name":"External Client"}`, http.StatusNotFound, first)
	newInvite := strings.TrimPrefix(reissued.Fragment, "guest=")
	f.call(-1, http.MethodGet, path, "", http.StatusOK, "X-Tayga-Guest-Invite", newInvite)
	f.call(0, http.MethodDelete, "/api/v1/calendar/events/"+created.ID, "", http.StatusOK)
	f.call(-1, http.MethodGet, path, "", http.StatusNotFound, "X-Tayga-Guest-Invite", newInvite)
}

func TestCalendarGuestOccurrenceWindow(t *testing.T) {
	event := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Tayga//Guest Test//EN\r\n" +
		"BEGIN:VEVENT\r\nUID:weekly\r\nDTSTAMP:20261202T090000Z\r\nDTSTART:20261202T100000Z\r\nDTEND:20261202T110000Z\r\n" +
		"RRULE:FREQ=WEEKLY;COUNT=3\r\nEXDATE:20261209T100000Z\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	for _, tc := range []struct {
		now  string
		open bool
	}{
		{"2026-12-02T09:44:59Z", false},
		{"2026-12-02T09:45:00Z", true},
		{"2026-12-02T11:59:59Z", true},
		{"2026-12-02T12:00:00Z", false},
		{"2026-12-09T10:15:00Z", false},
		{"2026-12-16T10:15:00Z", true},
		{"2026-12-23T10:15:00Z", false},
	} {
		now, _ := time.Parse(time.RFC3339, tc.now)
		if got := calendarGuestScheduled(event, now); got != tc.open {
			t.Errorf("%s: guest access open=%t, want %t", tc.now, got, tc.open)
		}
	}
}
