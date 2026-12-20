package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/vks"
)

func TestGomonSSO(t *testing.T) {
	f := newFileFixture(t)
	ctx := t.Context()
	reader, err := f.s.store.GetUserByID(ctx, f.users[1])
	if err != nil {
		t.Fatal(err)
	}
	ot, err := f.s.store.GetOAuthTokenByAccess(ctx, f.tokens[1])
	if err != nil {
		t.Fatal(err)
	}
	service := strings.Repeat("S", 48)
	t.Setenv("TEST_SSO", service)
	challenge := strings.Repeat("a", 43)
	ticket := strings.Repeat("f", 64)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req map[string]any
		if r.URL.Path != "/v1/integrations/tayga/sso" || r.Header.Get("Authorization") != "Bearer "+service ||
			json.Unmarshal(raw, &req) != nil || req["user_id"] != reader.ID || req["owner_id"] != f.users[0] || req["session_id"] != ot.ID || req["challenge"] != challenge ||
			strings.Contains(string(raw), ot.AccessToken) || strings.Contains(string(raw), ot.RefreshToken) {
			t.Error("wrong principal or credential in handoff")
		}
		json.NewEncoder(w).Encode(map[string]string{"ticket": ticket, "code": "abc-defg-hjk"})
	}))
	defer upstream.Close()
	g := config.GomonConfig{AllowNew: true, SSO: true, TenantID: reader.TenantID, DomainID: reader.DomainID, PublicURL: "https://meet.example.test", APIOrigins: []string{upstream.URL}, TokenEnv: "TEST_SSO"}
	f.s.cfg.VKS = config.VKSConfig{Enabled: true, Provider: "tayga_sfu", Gomon: g}
	f.s.SetMeetings(&meetings.Service{})
	created := f.call(0, "POST", "/api/v1/vks/meetings", `{"title":"Pilot","participants":["reader@example.com"],"gomon":true}`, 201)
	var m vks.Meeting
	if err := json.Unmarshal(created.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	join := "/api/v1/vks/join/" + m.Room
	start := f.call(1, "POST", join, "", 200)
	if !strings.Contains(start.Body.String(), g.PublicURL+"/tayga/"+m.Room) || strings.Contains(start.Body.String(), "ticket") {
		t.Fatal("unexpected launch URL")
	}
	f.call(2, "POST", join, "", 404, "X-Gomon-Challenge", challenge)
	f.call(1, "POST", join, "", 400, "X-Gomon-Challenge", "bad")
	handoff := f.call(1, "POST", join, "", 200, "X-Gomon-Challenge", challenge)
	if !strings.Contains(handoff.Body.String(), m.Room+"#ticket="+ticket) || handoff.Header().Get("Cache-Control") != "no-store" || strings.Contains(handoff.Body.String(), service) {
		t.Fatal("wrong handoff")
	}
	check := func(user, key string, status int) {
		b, _ := json.Marshal(map[string]string{"session_id": ot.ID, "user_id": user, "room": m.Room})
		f.call(-1, "POST", gomonCheckPath, string(b), status, "Authorization", "Bearer "+key)
	}
	check(reader.ID, "wrong", 404)
	check(f.users[0], service, 403)
	check(reader.ID, service, 204)
	next := &storage.OAuthToken{AccessToken: "access-new", RefreshToken: "refresh-new", UserID: reader.ID, ExpiresAt: time.Now().Add(time.Hour), RefreshExpiresAt: time.Now().Add(time.Hour)}
	if err := f.s.store.RotateOAuthToken(ctx, ot.RefreshToken, next); err != nil {
		t.Fatal(err)
	}
	check(reader.ID, service, 204)
	if err := f.s.store.DeleteOAuthToken(ctx, ot.ID); err != nil {
		t.Fatal(err)
	}
	check(reader.ID, service, 403)
}
