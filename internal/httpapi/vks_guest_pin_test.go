package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/vks"
)

const (
	pinTestMeetings = "/api/v1/vks/meetings"
	pinTestSession  = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
)

type testGuestPIN struct {
	URL       string    `json:"url"`
	PIN       string    `json:"pin"`
	ExpiresAt time.Time `json:"expires_at"`
	secret    string
}

func newGuestPINRoom(t *testing.T, body string) (*fileFixture, vks.Meeting) {
	t.Helper()
	f := newFileFixture(t)
	f.s.cfg.VKS = config.VKSConfig{Enabled: true, Provider: "tayga_sfu"}
	f.s.SetMeetings(testCalendarGuestMedia(t))
	var m vks.Meeting
	if err := json.Unmarshal(f.call(0, "POST", pinTestMeetings, body, 201).Body.Bytes(), &m); err != nil || m.Room == "" {
		t.Fatal("missing instant meeting", err)
	}
	return f, m
}

func issueTestGuestPIN(t *testing.T, f *fileFixture, room string) testGuestPIN {
	t.Helper()
	return issueTestGuestPINBody(t, f, room, "{}")
}

func issueTestGuestPINBody(t *testing.T, f *fileFixture, room, body string) testGuestPIN {
	t.Helper()
	w := f.call(0, "POST", pinTestMeetings+"/"+room+"/guest-link", body, 200)
	var link testGuestPIN
	if err := json.Unmarshal(w.Body.Bytes(), &link); err != nil || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("invalid or cacheable guest link response", err)
	}
	var ok bool
	link.secret, ok = strings.CutPrefix(link.URL, "https://files.example.com/meeting?room="+room+"#guest_pin=")
	if !ok || !isCalendarGuestSecret(link.secret) || !regexp.MustCompile(`^[0-9]{6}$`).MatchString(link.PIN) || !link.ExpiresAt.After(time.Now()) {
		t.Fatal("expected a fragment-only guest link, six-digit PIN and future expiration")
	}
	return link
}

func exchangeTestGuestPIN(t *testing.T, f *fileFixture, room, secret, pin string, status int) string {
	t.Helper()
	body := fmt.Sprintf(`{"link":%q,"pin":%q}`, secret, pin)
	w := f.call(-1, "POST", "/api/v1/vks/guest-pin/"+room, body, status)
	var result struct{ Invite string }
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("invalid or cacheable PIN exchange response", err)
	}
	if status == 200 {
		if !isCalendarGuestSecret(result.Invite) || result.Invite == secret {
			t.Fatal("expected a separate guest invitation after PIN validation")
		}
	} else if result.Invite != "" {
		t.Fatal("failed PIN exchange returned an invitation")
	}
	return result.Invite
}

func TestInstantGuestPINAdmission(t *testing.T) {
	f, m := newGuestPINRoom(t, `{"title":"Review","participants":["reader@example.com"]}`)
	manage := pinTestMeetings + "/" + m.Room + "/guest-link"
	f.call(-1, "POST", manage, "{}", 401)
	link := issueTestGuestPIN(t, f, m.Room)
	// Stale organizer tabs must not replace or revoke a newer invitation.
	f.call(0, "POST", manage, "{}", 409, "X-Tayga-Guest-Expires", "none")
	f.call(0, "DELETE", manage, "", 409, "X-Tayga-Guest-Expires", "none")
	for _, user := range []int{1, 2} {
		f.call(user, "POST", manage, "{}", 404)
		f.call(user, "DELETE", manage, "", 404)
	}
	path := calendarGuestPath + m.Room
	f.call(-1, "GET", "/meeting?room="+m.Room, "", 200)
	f.call(-1, "GET", path, "", 404, "X-Tayga-Guest-Invite", link.secret)
	invite := exchangeTestGuestPIN(t, f, m.Room, link.secret, link.PIN, 200)
	f.call(-1, "GET", path, "", 200, "X-Tayga-Guest-Invite", invite)
	f.call(-1, "GET", "/api/v1/me", "", 401, "X-Tayga-Guest-Invite", invite)

	checkList := func(user int, expires time.Time) {
		t.Helper()
		w := f.call(user, "GET", pinTestMeetings, "", 200)
		for _, private := range []string{link.secret, `"` + link.PIN + `"`, invite, calendarGuestHash("invite", invite), `"guest_pin"`, `"guest_token_hash"`} {
			if strings.Contains(w.Body.String(), private) {
				t.Fatal("private invitation data in meeting list")
			}
		}
		var list struct {
			Available bool `json:"guest_pin_available"`
			Meetings  []struct {
				Room      string    `json:"room"`
				Available bool      `json:"guest_pin_available"`
				ExpiresAt time.Time `json:"guest_pin_expires_at"`
			} `json:"meetings"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || !list.Available || len(list.Meetings) != 1 {
			t.Fatal("missing PIN capability or meeting", err)
		}
		item := list.Meetings[0]
		if item.Room != m.Room || item.Available != (user == 0) || !item.ExpiresAt.Equal(expires) {
			t.Fatalf("incorrect guest link visibility for user %d", user)
		}
	}
	checkList(0, link.ExpiresAt)
	checkList(1, time.Time{})
	if strings.Contains(f.call(2, "GET", pinTestMeetings, "", 200).Body.String(), m.Room) {
		t.Fatal("guest link exposed the meeting to an unrelated account")
	}

	guest := func(suffix, body string, status int) []byte {
		t.Helper()
		return f.call(-1, "POST", path+suffix, body, status, "X-Tayga-Guest-Invite", invite, "X-Tayga-Guest-Session", pinTestSession).Body.Bytes()
	}
	guest("/join", "", 403)
	guest("/waiting", `{"name":"Guest"}`, 200)
	guest("/join", "", 403)
	base := clusterSFUPrefix + m.Room
	var host sfuJoinResponse
	if err := json.Unmarshal(f.call(0, "POST", base+"/join", "", 201).Body.Bytes(), &host); err != nil || !host.CanModerateGuests {
		t.Fatal("owner cannot moderate PIN guests", err)
	}
	peer := base + "/participants/" + host.Session
	f.call(0, "POST", peer+"/offer", `{"sdp":"test offer"}`, 200)
	var state meetings.State
	if err := json.Unmarshal(f.call(0, "POST", peer+"/state", "{}", 200).Body.Bytes(), &state); err != nil || len(state.WaitingGuests) != 1 || state.WaitingGuests[0].Name != "Guest" {
		t.Fatal("missing PIN guest in lobby", err)
	}
	admit := base + "/waiting/" + state.WaitingGuests[0].ID
	f.call(1, "POST", admit, `{"decision":"admitted"}`, 404)
	f.call(0, "POST", admit, `{"decision":"admitted"}`, 204)
	f.call(-1, "POST", path+"/join", "", 403, "X-Tayga-Guest-Invite", invite, "X-Tayga-Guest-Session", "B"+pinTestSession[1:])
	var joined sfuJoinResponse
	if err := json.Unmarshal(guest("/join", "", 201), &joined); err != nil || joined.Session == "" || joined.CanModerateGuests {
		t.Fatal("guest failed to join as a participant", err)
	}
	peer = "/participants/" + joined.Session
	guest(peer+"/offer", `{"sdp":"test offer"}`, 200)
	guest(peer+"/state", "{}", 200)
	var revoked struct{ OK bool }
	if err := json.Unmarshal(f.call(0, "DELETE", manage, "", 200).Body.Bytes(), &revoked); err != nil || !revoked.OK {
		t.Fatal("guest link revocation not acknowledged", err)
	}
	checkList(0, time.Time{})
	exchangeTestGuestPIN(t, f, m.Room, link.secret, link.PIN, 404)
	guest(peer+"/state", "{}", 404)
}

func pinTestEmailInvite(t *testing.T, f *fileFixture) string {
	t.Helper()
	job, err := f.s.store.ClaimCalendarDelivery(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	email := regexp.MustCompile(`#guest=([A-Za-z0-9_-]{43})`).FindSubmatch(job.Data)
	if email == nil {
		t.Fatal("missing email guest invitation")
	}
	return string(email[1])
}

func TestInstantGuestPINRotationKeepsEmailInvitation(t *testing.T) {
	f, m := newGuestPINRoom(t, `{"title":"Demo","invite_by_email":true,"participants":["guest@other.test"]}`)
	email := pinTestEmailInvite(t, f)
	path := calendarGuestPath + m.Room
	f.call(-1, "POST", path+"/waiting", `{"name":"Mail guest"}`, 200, "X-Tayga-Guest-Invite", email, "X-Tayga-Guest-Session", pinTestSession)
	emailGuest := func() {
		t.Helper()
		f.call(-1, "GET", path+"/waiting", "", 200, "X-Tayga-Guest-Invite", email, "X-Tayga-Guest-Session", pinTestSession)
	}
	first := issueTestGuestPIN(t, f, m.Room)
	invite := exchangeTestGuestPIN(t, f, m.Room, first.secret, first.PIN, 200)
	emailGuest()
	// The same browser session must not inherit the email guest's lobby entry.
	f.call(-1, "GET", path+"/waiting", "", 404, "X-Tayga-Guest-Invite", invite, "X-Tayga-Guest-Session", pinTestSession)
	stale := httptest.NewRequest("POST", path+"/waiting", strings.NewReader(`{"name":"Guest"}`))
	stale.Header.Set("X-Tayga-Guest-Invite", invite)
	stale.Header.Set("X-Tayga-Guest-Session", pinTestSession)
	if room, ok, err := f.s.ClusterMeeting(stale); !ok || err != nil || room.Room != m.Room {
		t.Fatal("PIN guest could not reach the room coordinator", err)
	}

	second := issueTestGuestPIN(t, f, m.Room)
	if second.secret == first.secret {
		t.Fatal("link secret was reused")
	}
	exchangeTestGuestPIN(t, f, m.Room, first.secret, first.PIN, 404)
	f.call(-1, "GET", path, "", 404, "X-Tayga-Guest-Invite", invite)
	// The coordinator must recheck even a request routed before rotation.
	w := httptest.NewRecorder()
	f.s.ClusterMeetingHandler().ServeHTTP(w, stale)
	if w.Code != 404 {
		t.Fatalf("stale PIN guest reached lobby after rotation: %d", w.Code)
	}
	invite = exchangeTestGuestPIN(t, f, m.Room, second.secret, second.PIN, 200)
	f.call(-1, "GET", path, "", 200, "X-Tayga-Guest-Invite", invite)
	emailGuest()
	f.call(0, "DELETE", pinTestMeetings+"/"+m.Room+"/guest-link", "", 200)
	f.call(-1, "GET", path, "", 404, "X-Tayga-Guest-Invite", invite)
	emailGuest()
}

func TestInstantGuestPINLimitAndRoomIsolation(t *testing.T) {
	f, m := newGuestPINRoom(t, `{"title":"First"}`)
	var other vks.Meeting
	if err := json.Unmarshal(f.call(0, "POST", pinTestMeetings, `{"title":"Second"}`, 201).Body.Bytes(), &other); err != nil {
		t.Fatal(err)
	}
	a, b := issueTestGuestPIN(t, f, m.Room), issueTestGuestPIN(t, f, other.Room)
	exchangeTestGuestPIN(t, f, m.Room, b.secret, b.PIN, 404)
	wrong := "000000"
	if wrong == a.PIN {
		wrong = "000001"
	}
	for range 5 {
		exchangeTestGuestPIN(t, f, m.Room, a.secret, wrong, 403)
	}
	exchangeTestGuestPIN(t, f, m.Room, a.secret, a.PIN, 429)
	invite := exchangeTestGuestPIN(t, f, other.Room, b.secret, b.PIN, 200)
	f.call(-1, "GET", calendarGuestPath+m.Room, "", 404, "X-Tayga-Guest-Invite", invite)
	f.call(-1, "GET", calendarGuestPath+other.Room, "", 200, "X-Tayga-Guest-Invite", invite)
}

func TestInstantGuestPINExpiryOnOlderRoom(t *testing.T) {
	f, m := newGuestPINRoom(t, `{"title":"Review","invite_by_email":true,"participants":["guest@other.test"]}`)
	email := pinTestEmailInvite(t, f)
	age := func(stamp time.Time) {
		t.Helper()
		key := "vks.meeting:" + m.Room
		saved, ok, err := f.s.store.GetSetting(t.Context(), key)
		if err != nil || !ok {
			t.Fatal("missing stored meeting", err)
		}
		updated := strings.Replace(saved, stamp.Format(time.RFC3339Nano), time.Now().UTC().Add(-3*time.Hour).Format(time.RFC3339Nano), 1)
		if updated == saved {
			t.Fatal("missing timestamp in stored meeting")
		}
		if err := f.s.store.PutSetting(t.Context(), key, updated); err != nil {
			t.Fatal(err)
		}
	}
	age(m.CreatedAt.Add(vks.GuestLifetime))
	start := time.Now()
	link := issueTestGuestPIN(t, f, m.Room)
	if link.ExpiresAt.Before(start.Add(vks.GuestLifetime-time.Second)) || link.ExpiresAt.After(time.Now().Add(vks.GuestLifetime+time.Second)) {
		t.Fatal("guest PIN lifetime should begin at issuance")
	}
	invite := exchangeTestGuestPIN(t, f, m.Room, link.secret, link.PIN, 200)
	f.call(-1, "GET", calendarGuestPath+m.Room, "", 200, "X-Tayga-Guest-Invite", invite)
	// A new PIN link must not extend an expired email invitation.
	f.call(-1, "GET", calendarGuestPath+m.Room, "", 404, "X-Tayga-Guest-Invite", email)
	age(link.ExpiresAt)
	exchangeTestGuestPIN(t, f, m.Room, link.secret, link.PIN, 404)
	f.call(-1, "GET", calendarGuestPath+m.Room, "", 404, "X-Tayga-Guest-Invite", invite)
}

func TestDirectPINIsSessionBoundAndIndependentOfEmail(t *testing.T) {
	f, m := newGuestPINRoom(t, `{"title":"Guest access","invite_by_email":true,"participants":["guest@other.test"]}`)
	path, manage := calendarGuestPath+m.Room, pinTestMeetings+"/"+m.Room+"/guest-link"
	email := pinTestEmailInvite(t, f)
	f.call(0, "POST", manage, `{"admission":"unknown"}`, 400)
	link := issueTestGuestPINBody(t, f, m.Room, `{"admission":"direct"}`)
	if delta := link.ExpiresAt.Sub(m.CreatedAt); delta < 24*time.Hour || delta > 24*time.Hour+time.Minute {
		t.Fatalf("unexpected link lifetime %v", delta)
	}
	if !strings.Contains(f.call(0, "GET", pinTestMeetings, "", 200).Body.String(), `"guest_pin_direct":true`) {
		t.Fatal("owner lost PIN mode")
	}
	invite := exchangeTestGuestPIN(t, f, m.Room, link.secret, link.PIN, 200)
	guest := func(token, suffix, body string, status int) []byte {
		t.Helper()
		return f.call(-1, "POST", path+suffix, body, status, "X-Tayga-Guest-Invite", token, "X-Tayga-Guest-Session", pinTestSession).Body.Bytes()
	}
	for token, direct := range map[string]bool{email: false, invite: true} {
		w := f.call(-1, "GET", path, "", 200, "X-Tayga-Guest-Invite", token)
		if strings.Contains(w.Body.String(), `"direct_entry":true`) != direct {
			t.Fatal("wrong preview mode")
		}
	}
	guest(email, "/waiting", `{"name":"Mail","direct":true}`, 400)
	guest(email, "/waiting", `{"name":"Mail"}`, 200)
	guest(email, "/join", "", 403)
	guest(invite, "/join", "", 403)
	guest(invite, "/waiting", `{"name":" "}`, 400)
	if !strings.Contains(string(guest(invite, "/waiting", `{"name":"Guest"}`, 200)), `"admitted"`) {
		t.Fatal("valid PIN still requires owner")
	}
	var j sfuJoinResponse
	if err := json.Unmarshal(guest(invite, "/join", "", 201), &j); err != nil || j.Session == "" || j.CanModerateGuests {
		t.Fatal("guest role", err)
	}
	peer := "/participants/" + j.Session
	guest(invite, peer+"/offer", `{"sdp":"test offer"}`, 200)
	guest(invite, peer+"/state", `{"effect":"winter"}`, 400)
	guest(email, peer+"/state", "{}", 404)
	emailHeaders := []string{"X-Tayga-Guest-Type", "email", "X-Tayga-Guest-Expires", m.CreatedAt.Add(24 * time.Hour).Format(time.RFC3339Nano)}
	f.call(1, "DELETE", manage, "", 404, emailHeaders...)
	f.call(0, "DELETE", manage, "", 200, emailHeaders...)
	f.call(-1, "GET", path, "", 404, "X-Tayga-Guest-Invite", email)
	guest(invite, peer+"/state", "{}", 200)

	// Advance past the admission deadline without expiring the live participant lease.
	key := "vks.meeting:" + m.Room
	saved, _, _ := f.s.store.GetSetting(t.Context(), key)
	saved = strings.Replace(saved, link.ExpiresAt.Format(time.RFC3339Nano), time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), 1)
	if err := f.s.store.PutSetting(t.Context(), key, saved); err != nil {
		t.Fatal(err)
	}
	exchangeTestGuestPIN(t, f, m.Room, link.secret, link.PIN, 404)
	guest(invite, "/waiting", `{"name":"Again"}`, 404)
	guest(invite, "/join", "", 404)
	guest(invite, peer+"/state", "{}", 200)
	id, _ := calendarMeetingID(m.Room)
	if hashes, err := f.s.ClusterGuestInvites(t.Context(), m.TenantID, id); err != nil || len(hashes) != 1 {
		t.Fatal("existing lease not kept on restore", err)
	}
	next := issueTestGuestPINBody(t, f, m.Room, `{"admission":"approval"}`)
	guest(invite, peer+"/state", "{}", 404)
	nextInvite := exchangeTestGuestPIN(t, f, m.Room, next.secret, next.PIN, 200)
	guest(nextInvite, "/waiting", `{"name":"Guest"}`, 200)
	guest(nextInvite, "/join", "", 403)
	f.call(0, "DELETE", manage, "", 200)
	exchangeTestGuestPIN(t, f, m.Room, next.secret, next.PIN, 404)
	exchangeTestGuestPIN(t, f, m.Room, link.secret, link.PIN, 404)
}
