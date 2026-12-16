package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/flowsync"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestAdminFlowSyncDiagnosticsShutdown(t *testing.T) {
	f := newFileFixture(t)
	f.s.cfg.Cluster.RuntimeWorkspace = true
	f.s.cfg.HTTP.Listen = "127.0.0.1:0"
	f.s.cfg.HTTP.TLSListen = ""
	f.s.cfg.Mattermost.Enabled = false
	f.s.cfg.FlowSync.Enabled = true
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := f.s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "https://files.example.com/EWS/Exchange.asmx", nil)
	req.Header.Set("Authorization", "Bearer "+f.tokens[0])
	w := httptest.NewRecorder()
	f.s.servers[0].Handler.ServeHTTP(w, req)
	cancel()
	deadline, done := context.WithTimeout(t.Context(), 5*time.Second)
	defer done()
	f.s.WaitForShutdown(deadline)
	rows, err := f.s.store.ReadFlowDiagnostics(deadline, f.users[0], time.Now().Add(-time.Hour))
	if err != nil || len(rows) != 1 || rows[0].RequestID != w.Header().Get("X-FlowSync-Request-ID") {
		t.Fatalf("unfinished final diagnostics batch: %d rows, %v", len(rows), err)
	}
}

func TestAdminFlowSyncDiagnostics(t *testing.T) {
	ctx := t.Context()
	cfg := config.Default()
	cfg.FlowSync.Enabled = true
	cfg.FlowSync.MAPIHTTPExperimental = true
	cfg.HTTP.PublicURL = "https://mail.example.test"
	cfg.HTTP.Admins = nil
	cfg.Storage.SQLite.Path = filepath.Join(t.TempDir(), "flowsync.db")
	st, err := storage.Open(ctx, cfg.Storage)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	verifyAdminFlowSyncDiagnostics(t, cfg, st)
}

func TestAdminFlowSyncDiagnosticsPostgres(t *testing.T) {
	st, _ := postgresfixture.Open(t)
	cfg := config.Default()
	cfg.FlowSync.Enabled = true
	cfg.FlowSync.MAPIHTTPExperimental = true
	cfg.HTTP.PublicURL = "https://mail.example.test"
	cfg.HTTP.Admins = nil
	verifyAdminFlowSyncDiagnostics(t, cfg, st)
}

func verifyAdminFlowSyncDiagnostics(t *testing.T, cfg *config.Config, st storage.Driver) {
	ctx := t.Context()
	tenant, err := st.CreateTenant(ctx, "test")
	if err != nil {
		t.Fatal(err)
	}
	one, err := st.CreateDomain(ctx, tenant.ID, "one.test")
	if err != nil {
		t.Fatal(err)
	}
	two, err := st.CreateDomain(ctx, tenant.ID, "two.test")
	if err != nil {
		t.Fatal(err)
	}
	layer := auth.NewLayer(st, cfg.LDAP, cfg.MFA, cfg.OIDC)
	makeUser := func(domain, name, roles string) (string, string) {
		u, err := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain, LocalPart: strings.Split(name, "@")[0], Email: name, Enabled: true, Roles: roles, AuthSource: "local"})
		if err != nil {
			t.Fatal(err)
		}
		pair, err := layer.Tokens.IssueTokens(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		return u.ID, pair.AccessToken
	}
	admin, adminToken := makeUser(one.ID, "admin@one.test", storage.RoleDomainAdmin)
	if err := st.SetDomainAdminDomains(ctx, admin, []string{one.ID}); err != nil {
		t.Fatal(err)
	}
	user, token := makeUser(one.ID, "user@one.test", storage.RoleUser)
	other, otherToken := makeUser(two.ID, "other@two.test", storage.RoleUser)
	if err := st.EnsureDAVDefaults(ctx, user); err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnsureFlowSyncDevice(ctx, other, "private-other-device", "phone"); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateEWSStream(ctx, other, "private-other-subscription", []byte("{}")); err != nil {
		t.Fatal(err)
	}
	ms := mailstore.New(t.TempDir())
	server := New(cfg, nil, st, layer, ms, nil, nil)
	stop := server.StartFlowSyncHistory()
	defer stop()
	handler := server.Handler()
	request := func(method, path, key, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "https://mail.example.test"+path, strings.NewReader(body))
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		r.Header.Set("User-Agent", "MacOutlook/16 private-agent")
		r.Header.Set("Cookie", "private-cookie")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d want %d", method, path, w.Code, want)
		}
		return w
	}
	path := "/api/v1/admin/users/" + user + "/flowsync"
	request("GET", path, "", "", 401)
	request("GET", path, token, "", 403)
	request("GET", "/api/v1/admin/users/"+other+"/flowsync", adminToken, "", 403)
	request("POST", path, adminToken, "", 405)
	request("GET", "/EWS/Exchange.asmx", otherToken, "", 200)
	request("GET", "/EWS/Exchange.asmx", "", "", 401)
	get := func() flowsync.DiagnosticSnapshot {
		t.Helper()
		w := request("GET", path, adminToken, "", 200)
		if !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Fatal("cacheable diagnostics")
		}
		for _, secret := range []string{"private-", token, otherToken, other, "ServiceProbe", "SubscriptionId", "<Status>", "mailbox_id"} {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatal("response contains sensitive or unrelated data")
			}
		}
		var snapshot flowsync.DiagnosticSnapshot
		if err := json.Unmarshal(w.Body.Bytes(), &snapshot); err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	if snap := get(); len(snap.Events) != 0 || !snap.Enabled || !snap.MAPIEnabled {
		t.Fatalf("unexpected start: %+v", snap)
	}
	request("POST", "/EWS/Exchange.asmx", token, `<Subscribe><StreamingSubscriptionRequest SubscribeToAllFolders="true"><EventTypes><EventType>CreatedEvent</EventType></EventTypes></StreamingSubscriptionRequest></Subscribe>`, 200)
	request("POST", "/EWS/Exchange.asmx", token, `<SyncFolderItems><SyncFolderId><DistinguishedFolderId Id="contacts"/></SyncFolderId></SyncFolderItems>`, 200)
	request("POST", "/Microsoft-Server-ActiveSync?Cmd=FolderSync&DeviceId=private-mobile&DeviceType=iPhone", token, `<FolderSync><SyncKey>0</SyncKey></FolderSync>`, 200)
	request("POST", "/Microsoft-Server-ActiveSync?Cmd=Sync&DeviceId=private-mobile&DeviceType=iPhone", token, `<Sync><Collections><Collection><SyncKey>0</SyncKey><CollectionId>private-unknown</CollectionId></Collection></Collections></Sync>`, 200)
	request("POST", "/mapi/emsmdb", token, "", 200)
	w := request("POST", "/EWS/Exchange.asmx", token, `<GetFolder><FolderIds><DistinguishedFolderId Id="archivemsgfolderroot"/><FolderId Id="private-folder"/></FolderIds></GetFolder>`, 200)
	snap := get()
	if len(snap.Events) != 6 || snap.EWSSubscriptions != 1 || len(snap.Devices) != 1 || snap.LastSync["ews"].Folder != "contacts" || snap.LastSync["activesync"].Command != "FolderSync" {
		t.Fatalf("unexpected overview: %+v", snap)
	}
	if snap.LastFailure == nil || snap.LastFailure.RequestID != w.Header().Get("X-FlowSync-Request-ID") || snap.LastFailure.Folder != "archivemsgfolderroot" || snap.LastFailure.Client != "Outlook Mac" || snap.LastFailure.Code != "ErrorFolderNotFound" || snap.LastFailure.HTTP != 200 {
		t.Fatalf("missing failed response %+v", snap.LastFailure)
	}
	if snap.Events[1].Code != "mapi_status_7" || snap.Events[2].Code != "EAS 8" || snap.Events[2].Device != snap.Devices[0].ID {
		t.Fatalf("missing protocol errors: %+v", snap.Events)
	}
	stop()
	// Restart with an empty in-memory collector and the same database.
	server = New(cfg, nil, st, layer, ms, nil, nil)
	stopAgain := server.StartFlowSyncHistory()
	defer stopAgain()
	handler = server.Handler()
	request("GET", "/api/v1/admin/users/"+other+"/flowsync", adminToken, "", 403)
	reloaded := get()
	if reloaded.HistoryIncomplete || reloaded.StartedAt == nil || len(reloaded.Events) != 6 ||
		reloaded.LastFailure == nil || !reloaded.LastFailure.BeforeStart || reloaded.LastFailure.RequestID != snap.LastFailure.RequestID ||
		!reloaded.LastSync["ews"].BeforeStart || !reloaded.LastSync["activesync"].BeforeStart || reloaded.EWSSubscriptions != 1 {
		t.Fatalf("history after restart: %+v", reloaded)
	}
	request("POST", "/EWS/Exchange.asmx", token, `<SyncFolderItems><SyncFolderId><DistinguishedFolderId Id="contacts"/></SyncFolderId></SyncFolderItems>`, 200)
	if s := get(); len(s.Events) != 7 || s.Events[0].BeforeStart || !s.Events[1].BeforeStart ||
		s.LastSync["ews"].BeforeStart || s.LastSync["ews"].RequestID != s.Events[0].RequestID {
		t.Fatalf("history after next sync: %+v", s)
	}
	t.Run("EWSFolderRecovery", func(t *testing.T) {
		verifyEWSFolderRecovery(t, st, ms, user, other, token, adminToken, request, func() {
			handler = New(cfg, nil, st, layer, ms, nil, nil).Handler()
		})
	})
	if err := st.SetDomainAdminDomains(ctx, admin, []string{two.ID}); err != nil {
		t.Fatal(err)
	}
	request(http.MethodGet, path, adminToken, "", 403)
}
