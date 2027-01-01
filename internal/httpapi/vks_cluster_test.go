package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/vks"
)

func clusterSFURequest(method, path, token string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return r
}

func TestClusterMeetingRoutesOnlyAuthorizedSFUActions(t *testing.T) {
	f := newFileFixture(t)
	ctx := t.Context()
	f.s.cfg.VKS = config.VKSConfig{Enabled: true, Provider: string(vks.ProviderSFU)}
	user, err := f.s.store.GetUserByID(ctx, f.users[0])
	if err != nil {
		t.Fatal(err)
	}
	store := vks.Meetings{Store: f.s.store, Policy: vks.Effective{Enabled: true, Provider: vks.ProviderSFU}}
	m, err := store.Create(ctx, user, "Quarterly review", []string{f.users[1]})
	if err != nil {
		t.Fatal(err)
	}
	base := clusterSFUPrefix + m.Room
	member := "/participants/" + storage.NewID()
	for _, tc := range []struct{ method, path string }{
		{"GET", base}, {"POST", base + "/join"}, {"DELETE", base + member},
		{"POST", base + member + "/offer"}, {"POST", base + member + "/state"}, {"POST", base + member + "/dial"},
	} {
		r := clusterSFURequest(tc.method, tc.path, f.tokens[1])
		r.Header.Set("X-Tayga-Cluster-Account", "meeting:spoofed:other")
		got, route, err := f.s.ClusterMeeting(r)
		if err != nil || !route || got.Room != m.Room || got.OwnerID != user.ID || got.TenantID != user.TenantID {
			t.Fatalf("%s %s: route=%v err=%v meeting=%+v", tc.method, tc.path, route, err, got)
		}
	}
	if len(f.s.authn.Sessions()) != 0 {
		t.Fatal("frontend routing recorded a session")
	}
	for _, tc := range []struct{ method, path, token string }{
		{"GET", base, ""}, {"GET", base, "invalid"}, {"GET", base, f.tokens[2]},
		{"GET", clusterSFUPrefix + "tms-" + strings.Repeat("A", 32), f.tokens[0]},
		{"GET", clusterSFUPrefix + "tms-" + strings.Repeat("f", 32), f.tokens[0]},
		{"GET", base + "/join", f.tokens[0]}, {"POST", base + "/%6Aoin", f.tokens[0]},
		{"POST", base + "/waiting/" + storage.NewID(), f.tokens[0]},
		{"POST", base + "/participants/" + strings.Repeat("a", 36) + "/state", f.tokens[0]},
		{"POST", base + member + "/state/more", f.tokens[0]}, {"DELETE", base + member + "/offer", f.tokens[0]},
	} {
		if got, route, err := f.s.ClusterMeeting(clusterSFURequest(tc.method, tc.path, tc.token)); route || err == nil || got.Room != "" {
			t.Fatalf("routed invalid %s %s", tc.method, tc.path)
		}
	}

	// Only the coordinator records the session. No media is negotiated here.
	t.Setenv("TAYGA_CLUSTER_SFU_TEST_TOKEN", strings.Repeat("a", 40))
	svc, err := meetings.Start(ctx, config.MeetingsConfig{
		MediaTokenEnv: "TAYGA_CLUSTER_SFU_TEST_TOKEN",
		Nodes:         []config.MeetingNodeConfig{{URL: "https://media.invalid", Capacity: 20}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	f.s.SetMeetings(svc)
	h := f.s.ClusterMeetingHandler()
	check := func(r *http.Request, code int) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != code || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: got %d %s", r.Method, r.URL.Path, w.Code, w.Body)
		}
	}
	check(clusterSFURequest("POST", clusterJoinPrefix+m.Room, f.tokens[0]), 200)
	check(clusterSFURequest("POST", clusterJoinPrefix+m.Room, f.tokens[2]), 404)
	check(clusterSFURequest("GET", base, f.tokens[0]), 200)
	check(clusterSFURequest("POST", base+"/join", f.tokens[1]), 201)
	check(clusterSFURequest("POST", base+"/join", f.tokens[1]), 409)
	check(clusterSFURequest("GET", base, ""), 401)
	check(clusterSFURequest("GET", base, f.tokens[2]), 404)
	if len(f.s.authn.Sessions()) != 2 {
		t.Fatal("coordinator did not track authorized sessions")
	}

	for _, path := range []string{"/api/v1/vks/meetings", "/api/v1/vks/guest/" + m.Room, "/api/v1/me", "/api/v1/admin/vks/nodes"} {
		r := clusterSFURequest("GET", path, f.tokens[0])
		if _, route, err := f.s.ClusterMeeting(r); route || err != nil {
			t.Fatalf("intercepted %s", path)
		}
		check(r, 404)
	}
	disabled := false
	scope := vks.Scope{TenantID: user.TenantID, DomainID: user.DomainID}
	if err = f.s.vksPolicies().Save(ctx, scope, vks.Policy{Enabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	check(clusterSFURequest("POST", base+"/join", f.tokens[0]), 404)
	if err = f.s.vksPolicies().Save(ctx, scope, vks.Policy{}); err != nil {
		t.Fatal(err)
	}
	if err = f.s.store.UpdateUserEnabled(ctx, user.ID, false); err != nil {
		t.Fatal(err)
	}
	check(clusterSFURequest("GET", base, f.tokens[0]), 401)
}

func TestClusterMeetingRechecksChannelMembership(t *testing.T) {
	f := newFileFixture(t)
	ctx := t.Context()
	f.s.cfg.VKS = config.VKSConfig{Enabled: true, Provider: string(vks.ProviderSFU)}
	owner, err := f.s.store.GetUserByID(ctx, f.users[0])
	if err != nil {
		t.Fatal(err)
	}
	chats := chat.New(f.s.store)
	channel, err := chats.CreateChannel(ctx, owner, "private-room", "Private", "P")
	if err != nil {
		t.Fatal(err)
	}
	otherDomain, err := f.s.store.CreateDomain(ctx, owner.TenantID, "other.test")
	if err != nil {
		t.Fatal(err)
	}
	member, err := f.s.store.CreateUser(ctx, &storage.User{
		TenantID: owner.TenantID, DomainID: otherDomain.ID, LocalPart: "peer", Email: "peer@other.test", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := f.s.authn.Tokens.IssueTokens(ctx, member.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = chats.AddMember(ctx, owner, channel.ID, chat.ID(member.ID)); err != nil {
		t.Fatal(err)
	}
	m, err := (vks.Meetings{Store: f.s.store, Policy: vks.Effective{Enabled: true, Provider: vks.ProviderSFU}}).CreateForChannel(ctx, owner, channel.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := clusterSFURequest("POST", clusterSFUPrefix+m.Room+"/join", tokens.AccessToken)
	if _, route, err := f.s.ClusterMeeting(r); !route || err != nil {
		t.Fatalf("channel member: %v", err)
	}
	for _, domainID := range []string{owner.DomainID, member.DomainID} {
		scope := vks.Scope{TenantID: owner.TenantID, DomainID: domainID}
		otherProvider := vks.ProviderKontur
		if err = f.s.vksPolicies().Save(ctx, scope, vks.Policy{Provider: &otherProvider}); err != nil {
			t.Fatal(err)
		}
		if _, route, err := f.s.ClusterMeeting(r); route || err == nil {
			t.Fatalf("ignored domain policy for %s", domainID)
		}
		if err = f.s.vksPolicies().Save(ctx, scope, vks.Policy{}); err != nil {
			t.Fatal(err)
		}
	}
	if err = chats.RemoveMember(ctx, owner, channel.ID, chat.ID(member.ID)); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	f.s.ClusterMeetingHandler().ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("removed member reached coordinator: %d", w.Code)
	}
}

func TestClusterMeetingKeepsCalendarAndLobbyTogether(t *testing.T) {
	f := newFileFixture(t)
	ctx := t.Context()
	f.s.cfg.VKS = config.VKSConfig{Enabled: true, Provider: string(vks.ProviderSFU)}
	// Simulate different workspace, routing and room-coordinator processes.
	f.s.SetMeetings(&meetings.Service{})
	front := New(f.s.cfg, nil, f.s.store, f.s.authn, nil, nil, nil)
	worker := New(f.s.cfg, nil, f.s.store, f.s.authn, nil, nil, nil)
	worker.SetMeetings(testCalendarGuestMedia(t))
	cal, err := f.s.store.EnsureCalendar(ctx, f.users[0], "default", "Calendar")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := f.s.store.GetUserByID(ctx, f.users[0])
	if err != nil {
		t.Fatal(err)
	}
	endpoint := "/api/v1/calendar/calendars/" + cal.ID + "/events"
	var eventID string
	save := func(start time.Time, allow bool) *url.URL {
		t.Helper()
		method := "PUT"
		if eventID == "" {
			method = "POST"
		}
		body := fmt.Sprintf(`{"id":%q,"summary":"Review","start":%q,"end":%q,"create_video_meeting":%t,"allow_video_guests":%t,"attendees":[{"email":"reader@example.com"}]}`, eventID, start.Format(time.RFC3339), start.Add(time.Hour).Format(time.RFC3339), eventID == "", allow)
		res := f.call(0, method, endpoint, body, 200)
		var result struct {
			ID  string `json:"id"`
			URL string `json:"video_meeting_url"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil || result.ID == "" || result.URL == "" {
			t.Fatal("missing calendar link")
		}
		eventID = result.ID
		u, err := url.Parse(result.URL)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	start := time.Now().UTC()
	link := save(start.Add(time.Hour), true)
	room := link.Query().Get("room")
	roomID, valid := calendarMeetingID(room)
	invite := strings.TrimPrefix(link.Fragment, "guest=")
	if !valid || !isCalendarGuestSecret(invite) {
		t.Fatal("missing invitation")
	}
	const session = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	guestPath := calendarGuestPath + room
	base := clusterSFUPrefix + room
	guest := func(method, suffix, body string) *http.Request {
		r := httptest.NewRequest(method, guestPath+suffix, strings.NewReader(body))
		r.Header.Set("X-Tayga-Guest-Invite", invite)
		r.Header.Set("X-Tayga-Guest-Session", session)
		r.Header.Set("X-Tayga-Cluster-Account", "meeting:bogus-account:bogus-room")
		return r
	}
	host := func(suffix, body string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, base+suffix, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+f.tokens[0])
		return r
	}
	preview := func(r *http.Request, code int) {
		t.Helper()
		w := httptest.NewRecorder()
		if _, ok, err := front.ClusterMeeting(r); ok || err != nil {
			t.Fatal("preview attempted to place a room")
		}
		if !front.ClusterGuestPreview(w, r) || w.Code != code || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), invite) {
			t.Fatalf("preview got %d, want %d", w.Code, code)
		}
	}
	checkInvite := func(hash string) {
		t.Helper()
		got, err := worker.ClusterGuestInvites(ctx, owner.TenantID, roomID)
		if err != nil || len(got) > 1 || strings.Join(got, "") != hash {
			t.Fatalf("unanticipated current invitation, err=%v", err)
		}
	}
	preview(guest("GET", "", ""), 200)
	preview(httptest.NewRequest("GET", guestPath, nil), 404)
	checkInvite("")
	if _, ok, err := front.ClusterMeeting(guest("POST", "/waiting", `{"name":"Guest"}`)); ok || !errors.Is(err, ErrCalendarGuestSchedule) {
		t.Fatalf("early admission was not rejected: %v", err)
	}
	save(start, true)
	checkInvite(calendarGuestHash("invite", invite))
	if hash, err := worker.ClusterGuestInvites(ctx, "other-tenant", roomID); err != nil || len(hash) != 0 {
		t.Fatal("returned cross-tenant invitation")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := worker.ClusterGuestInvites(canceled, owner.TenantID, roomID); err == nil {
		t.Fatal("storage failure treated as revoked invitation")
	}
	route := func(r *http.Request) {
		t.Helper()
		m, ok, err := front.ClusterMeeting(r)
		if err != nil || !ok || !m.IsCalendar() || m.Room != room || m.OwnerID != owner.ID || m.TenantID != owner.TenantID {
			t.Fatalf("bad route for %s %s: %v", r.Method, r.URL.Path, err)
		}
	}
	h := worker.ClusterMeetingHandler()
	serve := func(r *http.Request, code int) []byte {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != code || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: got %d, want %d: %s", r.Method, r.URL.Path, w.Code, code, w.Body)
		}
		return w.Body.Bytes()
	}
	call := func(r *http.Request, code int) []byte {
		t.Helper()
		route(r)
		return serve(r, code)
	}
	deny := func(r *http.Request) {
		t.Helper()
		if _, ok, err := front.ClusterMeeting(r); ok || err == nil {
			t.Fatalf("untrusted request reached coordinator: %s", r.URL.Path)
		}
		serve(r, 404)
	}
	for _, suffix := range []string{"/%77aiting", "/waiting/" + storage.NewID(), "/join/extra", "/participants/bad/state", "/participants/" + storage.NewID() + "/offer/more"} {
		deny(guest("POST", suffix, ""))
	}
	noSession := guest("POST", "/waiting", "")
	noSession.Header.Del("X-Tayga-Guest-Session")
	deny(noSession)
	duplicate := guest("POST", "/waiting", "")
	duplicate.Header.Add("X-Tayga-Guest-Invite", invite)
	deny(duplicate)
	deny(guest("DELETE", "", ""))
	deny(clusterSFURequest("DELETE", base, f.tokens[1]))
	disabled := false
	scope := vks.Scope{TenantID: owner.TenantID, DomainID: owner.DomainID}
	if err := f.s.vksPolicies().Save(ctx, scope, vks.Policy{Enabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	deny(guest("POST", "/waiting", ""))
	preview(guest("GET", "", ""), 404)
	checkInvite("")
	if err := f.s.vksPolicies().Save(ctx, scope, vks.Policy{}); err != nil {
		t.Fatal(err)
	}
	deny(clusterSFURequest("POST", base+"/join", f.tokens[2]))
	route(clusterSFURequest("POST", base+"/join", f.tokens[1]))
	call(guest("POST", "/waiting", `{"name":"Guest"}`), 200)
	call(guest("GET", "/waiting", ""), 200)
	call(guest("DELETE", "/waiting", ""), 204)
	call(guest("POST", "/waiting", `{"name":"Guest"}`), 200)
	call(guest("POST", "/join", ""), 403)
	call(clusterSFURequest("POST", clusterJoinPrefix+room, f.tokens[0]), 200)
	var hostJoin, guestJoin sfuJoinResponse
	if err := json.Unmarshal(call(host("/join", ""), 201), &hostJoin); err != nil || !hostJoin.CanModerateGuests {
		t.Fatal("owner cannot moderate", err)
	}
	peer := "/participants/" + hostJoin.Session
	call(host(peer+"/offer", `{"sdp":"test offer"}`), 200)
	var state meetings.State
	if err := json.Unmarshal(call(host(peer+"/state", "{}"), 200), &state); err != nil || len(state.WaitingGuests) != 1 {
		t.Fatal("missing lobby entry", err)
	}
	ticket := "/waiting/" + state.WaitingGuests[0].ID
	deny(clusterSFURequest("POST", base+ticket, f.tokens[1]))
	call(host(ticket, `{"decision":"admitted"}`), 204)
	if err := json.Unmarshal(call(guest("POST", "/join", ""), 201), &guestJoin); err != nil || guestJoin.Session == "" || guestJoin.CanModerateGuests {
		t.Fatal("bad guest join", err)
	}
	peer = "/participants/" + guestJoin.Session
	call(guest("POST", peer+"/offer", `{"sdp":"test offer"}`), 200)
	call(guest("POST", peer+"/state", "{}"), 200)
	stale := guest("POST", peer+"/state", "{}")
	route(stale)
	save(start, false)
	checkInvite("")
	// Already routed but still pending on the backend at the moment of revocation.
	serve(stale, 404)
	deny(guest("GET", "/waiting", ""))
	preview(guest("GET", "", ""), 404)
	newLink := save(start, true)
	deny(guest("POST", "/waiting", ""))
	invite = strings.TrimPrefix(newLink.Fragment, "guest=")
	checkInvite(calendarGuestHash("invite", invite))
	preview(guest("GET", "", ""), 200)
	// Rotating the invitation also changes the identity of the same browser session.
	call(guest("DELETE", peer, ""), 404)
	f.call(0, "DELETE", "/api/v1/calendar/events/"+eventID, "", 200)
	checkInvite("")
	preview(guest("GET", "", ""), 404)
}
