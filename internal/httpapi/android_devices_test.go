package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/httpapi"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
)

func TestAndroidWorkspaceEnrollmentAndRevocation(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		testAndroidWorkspace(t, config.StorageConfig{Driver: "sqlite", SQLite: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "test.db")}})
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("TAYGA_TEST_ANDROID_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("set TAYGA_TEST_ANDROID_POSTGRES_DSN to an empty test database")
		}
		testAndroidWorkspace(t, config.StorageConfig{Driver: "postgres", Postgres: config.PostgresConfig{DSN: dsn}})
	})
}

func testAndroidWorkspace(t *testing.T, cfgStorage config.StorageConfig) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Mattermost.Enabled = true
	cfg.HTTP.Admins = []string{"admin@workspace.test"}
	cfg.Mailstore.Root = filepath.Join(dir, "mail")
	store, err := storage.Open(ctx, cfgStorage)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	layer := auth.NewLayer(store, cfg.LDAP, cfg.MFA, cfg.OIDC)
	hash, err := layer.Hasher.Hash("test-password")
	if err != nil {
		t.Fatal(err)
	}
	tenant, err := store.CreateTenant(ctx, "Workspace")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := store.CreateDomain(ctx, tenant.ID, "workspace.test")
	if err != nil {
		t.Fatal(err)
	}
	createUser := func(name string) *storage.User {
		t.Helper()
		user, err := store.CreateUser(ctx, &storage.User{DomainID: domain.ID, TenantID: tenant.ID,
			LocalPart: name, Email: name + "@" + domain.Name, PasswordHash: hash, Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		return user
	}
	admin, member := createUser("admin"), createUser("member")
	adminToken, err := layer.Tokens.IssueTokens(ctx, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	webToken, err := layer.Tokens.IssueTokens(ctx, member.ID)
	if err != nil {
		t.Fatal(err)
	}
	server := httpapi.New(cfg, slog.Default(), store, layer, mailstore.New(cfg.Mailstore.Root), nil, nil).Handler()
	call := func(method, path, authorization, cookie string, body any, status int) []byte {
		t.Helper()
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(payload))
		r.Header.Set("Authorization", authorization)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: auth.AndroidDeviceCookie, Value: cookie})
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, w.Code, status, w.Body.String())
		}
		return w.Body.Bytes()
	}
	const devices = "/api/v1/admin/android-devices"
	const checkIn = "/api/v1/android/check-in"
	const enroll = "/api/v1/android/enroll"
	const login = "/api/v1/auth/login"
	const refresh = "/api/v1/auth/token"
	const profile = "/api/v1/me"

	asAdmin := "Bearer " + adminToken.AccessToken
	asMember := "Bearer " + webToken.AccessToken
	call("GET", devices, asMember, "", nil, 403)
	var invitation struct {
		ID     string `json:"id"`
		Invite string `json:"invite"`
	}
	if err := json.Unmarshal(call("POST", devices, asAdmin, "", map[string]string{
		"email": member.Email, "label": "Рабочий телефон",
	}, 201), &invitation); err != nil {
		t.Fatal(err)
	}
	credential := strings.Repeat("X", 43)
	asDevice := "TaygaDevice " + credential
	data := map[string]string{"invite": invitation.Invite, "credential": credential, "os_version": "36", "app_version": "0.1.0", "model": "Test Android"}
	call("POST", checkIn, asDevice, "", data, 401)
	call("POST", enroll, "", "", data, 204)
	call("POST", enroll, "", "", data, 403)
	assertScreenCapture := func(want bool) {
		t.Helper()
		var result struct {
			Policy struct {
				Allow *bool `json:"allow_screen_capture"`
			} `json:"policy"`
		}
		if err := json.Unmarshal(call("POST", checkIn, asDevice, "", data, 200), &result); err != nil {
			t.Fatal(err)
		}
		if result.Policy.Allow == nil || *result.Policy.Allow != want {
			t.Fatalf("check-in screen capture = %v, want %v", result.Policy.Allow, want)
		}
	}
	assertScreenCapture(false)
	var class struct {
		ID string `json:"id"`
	}
	const classes = "/api/v1/admin/service-classes"
	screenClass := func(enabled bool) map[string]any {
		return map[string]any{"name": "Workspace", "config": map[string]any{
			"features": map[string]bool{"mobile_screen_capture": enabled},
		}}
	}
	if err := json.Unmarshal(call("POST", classes, asAdmin, "", screenClass(true), 201), &class); err != nil {
		t.Fatal(err)
	}
	call("PATCH", "/api/v1/admin/users/"+member.ID, asAdmin, "", map[string]string{"service_class_id": class.ID}, 200)
	assertScreenCapture(true)
	if output := call("GET", devices, asAdmin, "", nil, 200); !bytes.Contains(output, []byte(`"allow_screen_capture":true`)) {
		t.Fatalf("unexpected screen capture policy in inventory: %s", output)
	}
	call("PUT", classes+"/"+class.ID, asAdmin, "", screenClass(false), 200)
	assertScreenCapture(false)
	if output := call("GET", devices, asAdmin, "", nil, 200); bytes.Contains(output, []byte(invitation.Invite)) ||
		bytes.Contains(output, []byte(credential)) || !bytes.Contains(output, []byte("Test Android")) {
		t.Fatalf("unexpected inventory %s", output)
	}
	call("POST", login, "", credential, map[string]string{"email": admin.Email, "password": "test-password"}, 401)
	var result auth.LoginResult
	if err := json.Unmarshal(call("POST", login, "", credential, map[string]string{
		"email": member.Email, "password": "test-password",
	}, 200), &result); err != nil || result.Tokens == nil {
		t.Fatalf("login result: %v", err)
	}
	asMobile := "Bearer " + result.Tokens.AccessToken
	refreshBody := map[string]string{"grant_type": "refresh_token", "refresh_token": result.Tokens.RefreshToken}
	call("GET", profile, asMobile, credential, nil, 200)
	// Register both adapter sessions before checking cross-device reuse. A
	// cached Mattermost session must enforce the same binding as a new one.
	const chatProfile = "/api/v4/users/me"
	call("GET", chatProfile, asMobile, credential, nil, 200)
	call("GET", chatProfile, asMember, "", nil, 200)
	call("GET", chatProfile, asMobile, "", nil, 401)
	call("GET", chatProfile, asMember, credential, nil, 401)
	var teams []struct{ ID string }
	if err := json.Unmarshal(call("GET", "/api/v4/users/me/teams", asMobile, credential, nil, 200), &teams); err != nil || len(teams) != 1 {
		t.Fatalf("mobile chat teams: %v", err)
	}
	var channel struct{ ID string }
	if err := json.Unmarshal(call("POST", "/api/v4/channels", asMobile, credential, map[string]string{
		"team_id": teams[0].ID, "display_name": "Android", "name": "android-test", "type": "P",
	}, 201), &channel); err != nil || channel.ID == "" {
		t.Fatalf("mobile chat channel: %v", err)
	}
	post := map[string]string{"channel_id": channel.ID, "message": "Test message", "pending_post_id": "android-pending"}
	call("POST", "/api/v4/posts", asMobile, "", post, 401)
	call("POST", "/api/v4/posts", asMobile, credential, post, 201)
	call("POST", "/api/v4/posts", asMobile, credential, post, 201)
	var history struct{ Order []string }
	if err := json.Unmarshal(call("GET", "/api/v4/channels/"+channel.ID+"/posts?per_page=40&page=0", asMobile, credential, nil, 200), &history); err != nil || len(history.Order) != 1 {
		t.Fatalf("mobile chat retry returned %d posts: %v", len(history.Order), err)
	}
	const moduleSession = "/api/v1/android/module-session"
	const moduleBootstrap = "/api/v1/android/module-bootstrap"
	call("POST", moduleSession, asMember, "", nil, 401)
	call("GET", moduleBootstrap, "", "", nil, 404)
	call("GET", moduleBootstrap, "", credential, nil, 200)
	var module auth.TokenPair
	if err := json.Unmarshal(call("POST", moduleSession, asMobile, credential, nil, 200), &module); err != nil {
		t.Fatal(err)
	}
	if module.AccessToken == result.Tokens.AccessToken {
		t.Fatal("module reused native access token")
	}
	call("GET", profile, "Bearer "+module.AccessToken, credential, nil, 200)
	call("GET", profile, "Bearer "+module.AccessToken, "", nil, 401)
	call("GET", profile, asMobile, "", nil, 401)
	call("GET", profile, asMember, credential, nil, 401)
	call("POST", refresh, "", "", refreshBody, 401)
	var rotated auth.TokenPair
	if err := json.Unmarshal(call("POST", refresh, "", credential, refreshBody, 200), &rotated); err != nil {
		t.Fatal(err)
	}
	call("GET", chatProfile, asMobile, credential, nil, 401)
	asMobile = "Bearer " + rotated.AccessToken
	call("GET", chatProfile, asMobile, credential, nil, 200)
	call("GET", profile, asMobile, credential, nil, 200)
	call("GET", profile, asMobile, "", nil, 401)
	manage := devices + "/" + invitation.ID
	call("POST", manage, asAdmin, "", map[string]any{"action": "policy", "policy": map[string]any{
		"idle_seconds": 60, "allow_camera": false, "allow_microphone": true,
	}}, 204)
	if output := call("POST", checkIn, asDevice, "", data, 200); !bytes.Contains(output, []byte(`"idle_seconds":60`)) ||
		!bytes.Contains(output, []byte(`"allow_camera":false`)) {
		t.Fatalf("unexpected policy %s", output)
	}
	call("POST", manage, asAdmin, "", map[string]string{"action": "block"}, 204)
	call("GET", chatProfile, asMobile, credential, nil, 403)
	call("GET", profile, asMobile, credential, nil, 403)
	call("GET", profile, asMember, "", nil, 200)
	call("POST", manage, asAdmin, "", map[string]string{"action": "unblock"}, 204)
	call("GET", profile, asMobile, credential, nil, 200)
	call("POST", "/api/v1/android/logout", asMobile, credential, nil, 204)
	call("GET", chatProfile, asMobile, credential, nil, 401)
	call("GET", profile, "Bearer "+module.AccessToken, credential, nil, 401)
	call("GET", profile, asMobile, credential, nil, 401)
	if err := json.Unmarshal(call("POST", login, "", credential, map[string]string{
		"email": member.Email, "password": "test-password",
	}, 200), &result); err != nil {
		t.Fatal(err)
	}
	asMobile = "Bearer " + result.Tokens.AccessToken
	call("POST", manage, asAdmin, "", map[string]string{"action": "wipe"}, 409)
	wipe := map[string]string{"action": "wipe", "confirm_device_id": invitation.ID}
	call("POST", manage, asAdmin, "", wipe, 204)
	call("POST", manage, asAdmin, "", map[string]string{"action": "cancel_wipe"}, 204)
	call("POST", manage, asAdmin, "", wipe, 204)
	if output := call("POST", checkIn, asDevice, "", data, 200); !bytes.Contains(output, []byte(`"status":"wipe_sent"`)) {
		t.Fatalf("unexpected wipe status %s", output)
	}
	call("POST", manage, asAdmin, "", map[string]string{"action": "cancel_wipe"}, 409)
	call("GET", profile, asMobile, credential, nil, 403)
	call("GET", profile, asMember, "", nil, 200)
}
