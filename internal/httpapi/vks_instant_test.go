package httpapi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/notify"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/vks"
)

func TestInstantVideoGuestInvitation(t *testing.T) {
	f := newFileFixture(t)
	ctx := t.Context()
	f.s.cfg.VKS = config.VKSConfig{Enabled: true, Provider: "tayga_sfu"}
	f.s.SetMeetings(testCalendarGuestMedia(t))
	const endpoint = "/api/v1/vks/meetings"
	for _, body := range []string{
		`{"title":"Test","participants":["person@other.test"]}`,
		`{"title":"Test","invite_by_email":true,"participants":["missing@example.com"]}`,
		`{"title":"Test","invite_by_email":true,"participants":["guest@other.test","bad@host.test\r\nBcc:spam@other.test"]}`,
		`{"title":"Test","invite_by_email":true,"participants":["unknown"]}`,
	} {
		f.call(0, "POST", endpoint, body, 400)
	}
	if _, err := f.s.store.ClaimCalendarDelivery(ctx); err != storage.ErrNotFound {
		t.Fatal("invalid guest list produced a delivery")
	}
	if _, err := f.s.store.DB().Exec("CREATE TRIGGER fail_guest BEFORE INSERT ON calendar_deliveries BEGIN SELECT RAISE(ABORT, 'queue unavailable'); END;"); err != nil {
		t.Fatal(err)
	}
	const body = `{"title":"Обзор","participants":["owner@example.com","reader@example.com","person@other.test","PERSON@other.test"],"invite_by_email":true}`
	f.call(0, "POST", endpoint, body, 503)
	if _, err := f.s.store.DB().Exec("DROP TRIGGER fail_guest"); err != nil {
		t.Fatal(err)
	}
	if list := f.call(0, "GET", endpoint, "", 200); strings.Contains(list.Body.String(), "Обзор") {
		t.Fatal("room not rolled back")
	}
	response := f.call(0, "POST", endpoint, body, 201).Body.Bytes()
	var m vks.Meeting
	if err := json.Unmarshal(response, &m); err != nil || m.GuestCount != 1 || len(m.Participants) != 1 || m.Participants[0] != f.users[1] {
		t.Fatalf("bad participant list %v %+v", err, m)
	}
	job, err := f.s.store.ClaimCalendarDelivery(ctx)
	if err != nil || job.Recipient != "person@other.test" || job.Sender != "owner@example.com" || job.RecipientUserID != "" {
		t.Fatal("external envelope", err)
	}
	if _, err := f.s.store.ClaimCalendarDelivery(ctx); err != storage.ErrNotFound {
		t.Fatal("duplicate mail")
	}
	if err := f.s.deliverCalendarJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	queue, err := f.s.store.ListOutbound(ctx, 10)
	if err != nil || len(queue) != 1 || queue[0].EnvelopeTo != job.Recipient || !bytes.Equal(job.Data, queue[0].Data) {
		t.Fatal("incorrect outbound invitation", err)
	}
	link, err := url.Parse(string(regexp.MustCompile("https://[^[:space:]]+").Find(job.Data)))
	if err != nil || link.Host != "files.example.com" || link.Path != "/meeting" || link.Query().Get("room") != m.Room || link.Query().Has("guest") {
		t.Fatal("missing meeting link")
	}
	token := strings.TrimPrefix(link.Fragment, "guest=")
	if !isCalendarGuestSecret(token) {
		t.Fatal("missing fragment")
	}
	for _, out := range [][]byte{response, f.call(1, "GET", endpoint, "", 200).Body.Bytes()} {
		if bytes.Contains(out, []byte(token)) || bytes.Contains(out, []byte("guest_token_hash")) || bytes.Contains(out, []byte("person@other.test")) {
			t.Fatal("private invitation in meeting response")
		}
	}
	roomID, roomIDValid := calendarMeetingID(m.Room)
	if hash, e := f.s.ClusterGuestInvites(ctx, m.TenantID, roomID); e != nil || !roomIDValid || len(hash) != 1 || hash[0] != calendarGuestHash("invite", token) {
		t.Fatal("cluster invitation mismatch", e)
	}
	f.call(2, "POST", "/api/v1/vks/join/"+m.Room, "", 404)
	path := calendarGuestPath + m.Room
	f.call(-1, "GET", path, "", 404, "X-Tayga-Guest-Invite", base64.RawURLEncoding.EncodeToString(make([]byte, 32)))
	f.call(-1, "GET", path, "", 200, "X-Tayga-Guest-Invite", token)
	guest := func(suffix, body string, status int) []byte {
		return f.call(-1, "POST", path+suffix, body, status, "X-Tayga-Guest-Invite", token, "X-Tayga-Guest-Session", base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))).Body.Bytes()
	}
	guest("/waiting", `{"name":"Guest"}`, 200)
	guest("/join", "", 403)
	base := "/api/v1/vks/sfu/" + m.Room
	var host sfuJoinResponse
	if json.Unmarshal(f.call(0, "POST", base+"/join", "", 201).Body.Bytes(), &host) != nil || !host.CanModerateGuests {
		t.Fatal("no moderation")
	}
	participant := base + "/participants/" + host.Session
	f.call(0, "POST", participant+"/offer", `{"sdp":"test offer"}`, 200)
	var state meetings.State
	if json.Unmarshal(f.call(0, "POST", participant+"/state", "{}", 200).Body.Bytes(), &state) != nil || len(state.WaitingGuests) != 1 {
		t.Fatal("no guest in lobby")
	}
	admit := base + "/waiting/" + state.WaitingGuests[0].ID
	f.call(1, "POST", admit, `{"decision":"admitted"}`, 404)
	f.call(0, "POST", admit, `{"decision":"admitted"}`, 204)
	var join sfuJoinResponse
	if json.Unmarshal(guest("/join", "", 201), &join) != nil || join.Session == "" || join.CanModerateGuests {
		t.Fatal("guest not admitted or moderator")
	}
	saved, _, _ := f.s.store.GetSetting(ctx, "vks.meeting:"+m.Room)
	// Emulate a legacy room whose mail invitation promised a two-hour limit.
	var legacy map[string]json.RawMessage
	if err := json.Unmarshal([]byte(saved), &legacy); err != nil {
		t.Fatal(err)
	}
	delete(legacy, "guest_expires_at")
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	saved = strings.Replace(string(data), m.CreatedAt.Format(time.RFC3339Nano), time.Now().UTC().Add(-3*time.Hour).Format(time.RFC3339Nano), 1)
	if err := f.s.store.PutSetting(ctx, "vks.meeting:"+m.Room, saved); err != nil {
		t.Fatal(err)
	}
	f.call(-1, "GET", path, "", 404, "X-Tayga-Guest-Invite", token)
}

func TestInstantVideoSiblingGuest(t *testing.T) {
	f := newFileFixture(t)
	f.s.cfg.VKS = config.VKSConfig{Enabled: true, Provider: "tayga_sfu"}
	f.s.SetMeetings(testCalendarGuestMedia(t))
	ctx := t.Context()
	owner, _ := f.s.store.GetUserByID(ctx, f.users[0])
	domain, err := f.s.store.CreateDomain(ctx, owner.TenantID, "sibling.test")
	if err != nil {
		t.Fatal(err)
	}
	u, err := f.s.store.CreateUser(ctx, &storage.User{TenantID: domain.TenantID, DomainID: domain.ID, Email: "guest@sibling.test", LocalPart: "guest", AuthSource: "local", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	request := func(value string, want int) []byte {
		return f.call(0, "POST", "/api/v1/vks/meetings", fmt.Sprintf(`{"title":"Test","invite_by_email":true,"participants":[%q]}`, value), want).Body.Bytes()
	}
	request(u.ID, 400)
	var m vks.Meeting
	if json.Unmarshal(request(u.Email, 201), &m) != nil || len(m.Participants) != 0 || m.Allows(u) || m.GuestCount != 1 {
		t.Fatal("sibling account granted direct room access")
	}
	job, err := f.s.store.ClaimCalendarDelivery(ctx)
	if err != nil || job.RecipientUserID != u.ID || job.Recipient != u.Email {
		t.Fatal("local envelope", err)
	}
	hub := notify.NewHub()
	f.s.SetNotify(hub)
	var event notify.Event
	hub.SetSink(func(id string, e notify.Event) error {
		if id != u.ID {
			t.Fatal("invitation sent to wrong user")
		}
		event = e
		return nil
	})
	if err = f.s.deliverCalendarJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	msg, err := f.s.store.GetMessageByID(ctx, job.ID)
	if err != nil || msg.Subject != job.Subject || event.Kind != notify.KindMail || event.Href != "mail" {
		t.Fatal("expected an invitation email in local inbox", err)
	}
}

func TestInstantVideoGuestRetry(t *testing.T) {
	f := newFileFixture(t)
	ctx := t.Context()
	owner, err := f.s.store.GetUserByID(ctx, f.users[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.store.DB().Exec("CREATE TABLE dynamic_cluster_meeting_creates (request_hash BYTEA PRIMARY KEY, payload_hash BYTEA NOT NULL, room_name TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	manager := vks.Meetings{Store: f.s.store, Policy: vks.Effective{Provider: vks.ProviderSFU}, CreateKey: "repeat", GuestLink: func(room string) (string, string) { return "https://example.test/meeting?room=" + room, "test-hash" }}
	create := func(address string) (vks.Meeting, error) {
		return manager.CreateWithWebinar(ctx, owner, "Test", []string{"reader@example.com", address}, true)
	}
	m, err := create("guest@outside.test")
	if err != nil || !m.Webinar || m.GuestCount != 1 || len(m.Participants) != 1 || m.Participants[0] != f.users[1] {
		t.Fatal("webinar guest counted as speaker", err)
	}
	again, err := create("Guest@outside.test")
	if err != nil || again.Room != m.Room {
		t.Fatal("retry changed room", err)
	}
	if _, err = create("other@outside.test"); !errors.Is(err, vks.ErrMeetingCreateConflict) {
		t.Fatal("new guest on old request", err)
	}
	if _, err = f.s.store.ClaimCalendarDelivery(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.store.ClaimCalendarDelivery(ctx); !errors.Is(err, storage.ErrNotFound) {
		t.Fatal("repeated invitation", err)
	}
}
