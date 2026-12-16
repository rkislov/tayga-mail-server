// SPDX-License-Identifier: Apache-2.0
package httpapi_test

import (
	"encoding/json"
	"encoding/pem"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/auth"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/httpapi"
	"github.com/tayga/tms/internal/mediaserver"
	"github.com/tayga/tms/internal/meetingmedia"
	"github.com/tayga/tms/internal/meetings"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/vks"
)

func TestVKSRecordingArchive(t *testing.T) {
	t.Run("meeting", func(t *testing.T) { testVKSRecordingArchive(t, false) })
	t.Run("webinar", func(t *testing.T) { testVKSRecordingArchive(t, true) })
}

func testVKSRecordingArchive(t *testing.T, webinar bool) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.SQLite.Path = filepath.Join(dir, "db")
	cfg.FlowSync.Enabled = false
	cfg.VKS.Enabled = true
	cfg.VKS.Provider = string(vks.ProviderSFU)
	cfg.HTTP.PublicURL = "https://mail.example.test"
	st, err := storage.Open(ctx, cfg.Storage)
	must(err)
	defer st.Close()
	layer := auth.NewLayer(st, cfg.LDAP, cfg.MFA, cfg.OIDC)
	tenant, err := st.CreateTenant(ctx, "Archive")
	must(err)
	domain, err := st.CreateDomain(ctx, tenant.ID, "example.test")
	must(err)
	user := func(name string) (*storage.User, string) {
		u, err := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: name + "@example.test", LocalPart: name, Enabled: true, Roles: storage.RoleUser, AuthSource: "local"})
		must(err)
		p, err := layer.Tokens.IssueTokens(ctx, u.ID)
		must(err)
		return u, p.AccessToken
	}
	host, token := user("owner")
	participant, other := user("attendee")
	m, err := (vks.Meetings{Store: st, Policy: vks.Effective{Enabled: true, Provider: vks.ProviderSFU}}).CreateWithWebinar(ctx, host, "Archive", []string{participant.ID}, webinar)
	must(err)
	room := uuid.MustParse(strings.TrimPrefix(m.Room, "tms-")).String()
	const key = "local-media-token-for-archive-authorization"
	binary, err := os.Executable()
	must(err)
	t.Setenv("ARCHIVE_TEST_TOKEN", key)
	cfg.Meetings = config.MeetingsConfig{Recording: true, MediaTokenEnv: "ARCHIVE_TEST_TOKEN", MediaCAFile: filepath.Join(dir, "ca.pem")}
	root := filepath.Join(dir, "archives")
	var nodes []*mediaserver.Node
	var cert []byte
	for range 2 {
		node, err := mediaserver.Start(ctx, mediaserver.Options{Listen: "127.0.0.1:0", Token: key, Capacity: 25, RecordDir: root, RecordFFmpeg: binary})
		must(err)
		nodes = append(nodes, node)
		defer node.Close()
		ep := httptest.NewTLSServer(node)
		defer ep.Close()
		cert = append(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ep.Certificate().Raw})...)
		cfg.Meetings.Nodes = append(cfg.Meetings.Nodes, config.MeetingNodeConfig{URL: ep.URL, Capacity: 25})
	}
	must(os.WriteFile(cfg.Meetings.MediaCAFile, cert, 0600))
	group := uuid.NewString()
	scope := meetingmedia.ArchiveScope(tenant.ID, host.ID, room)
	create := func(id, scope string, part int, ready bool) {
		base := filepath.Join(root, id)
		must(os.Mkdir(base, 0700))
		data, err := json.Marshal(map[string]any{"State": "ready", "ID": id, "GroupID": group, "Part": part, "Scope": scope, "Room": room, "Started": time.Now().UTC(), "DurationMS": 1000, "Automatic": true, "Transcribed": part == 1})
		must(err)
		for name, value := range map[string]string{"manifest.json": string(data), "conference.mp4": "abcdefghij", "mix.wav": "test audio", "minutes.txt": "пример", "transcript.txt": "реплики", "other.mp4": "private", "screen.mp4.partial.mp4": "unfinished"} {
			must(os.WriteFile(filepath.Join(base, name), []byte(value), 0600))
		}
		if ready {
			must(os.WriteFile(filepath.Join(base, ".tayga-recording-complete"), []byte(id), 0600))
		}
	}
	create(group, scope, 1, true)
	second, foreign, pending := uuid.NewString(), uuid.NewString(), uuid.NewString()
	create(second, scope, 2, true)
	create(foreign, meetingmedia.ArchiveScope("another", host.ID, room), 3, true)
	create(pending, scope, 4, false)
	must(os.Symlink(filepath.Join(dir, "ca.pem"), filepath.Join(root, group, "screen.mp4")))
	must(os.Symlink(filepath.Join(root, group), filepath.Join(root, uuid.NewString())))
	// An empty live service has no room, member or coordinator session. The
	// meeting in the database is the only supported source of access rights.
	api := httpapi.New(cfg, slog.Default(), st, layer, nil, nil, nil)
	api.SetMeetings(&meetings.Service{})
	h := api.Handler()
	base := "/api/v1/vks/recordings/" + m.Room
	send := func(method, path, bearer, span string, cookie *http.Cookie, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "https://mail.example.test"+path, nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if span != "" {
			req.Header.Set("Range", span)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s got %d want %d", method, path, rec.Code, want)
		}
		return rec
	}
	file := base + "/" + second + "/conference.mp4"
	send("GET", base, "", "", nil, 401)
	send("GET", base, other, "", nil, 404)
	send("GET", file, other, "", nil, 404)
	send("POST", file+"/ticket", other, "", nil, 404)
	if webinar {
		// Viewers in the same domain may attend but never see files or issue download grants.
		_, viewer := user("viewer")
		send("GET", base, viewer, "", nil, 404)
		send("GET", file, viewer, "", nil, 404)
		send("POST", file+"/ticket", viewer, "", nil, 404)
	}
	index := func(partial bool) {
		res := send("GET", base, token, "", nil, 200)
		var list meetingmedia.ArchiveList
		must(json.Unmarshal(res.Body.Bytes(), &list))
		if list.Partial != partial || len(list.Recordings) != 2 || strings.Contains(res.Body.String(), scope) {
			t.Fatalf("invalid index: %+v", list)
		}
		for _, p := range list.Recordings {
			expected := 2
			if p.ID == group {
				expected = 4
				if len(p.Files) != 4 || p.Files[1].Name != "minutes.txt" || p.Files[2].Name != "transcript.txt" {
					t.Fatal("documents missing at top of archive", p.Files)
				}
			}
			if !p.Valid() || !p.Automatic || p.GroupID != group || len(p.Files) != expected {
				t.Fatal("wrong files", p)
			}
		}
	}
	index(false)
	for _, doc := range []string{"minutes.txt", "transcript.txt"} {
		target := base + "/" + group + "/" + doc
		send("GET", target, other, "", nil, 404)
		send("GET", base+"/"+second+"/"+doc, token, "", nil, 404)
		got := send("GET", target, token, "", nil, 200)
		if got.Header().Get("Content-Type") != "text/plain; charset=utf-8" || (doc == "minutes.txt" && got.Body.String() != "пример") {
			t.Fatal("invalid transcript or minutes")
		}
	}
	for _, suffix := range []string{group + "/manifest.json", group + "/screen.mp4", group + "/other.mp4", pending + "/conference.mp4", foreign + "/conference.mp4", group + "/screen.mp4.partial.mp4"} {
		send("GET", base+"/"+suffix, token, "", nil, 404)
	}
	res := send("GET", file, token, "bytes=2-5", nil, 206)
	if res.Body.String() != "cdef" || res.Header().Get("Content-Range") != "bytes 2-5/10" || res.Header().Get("Content-Length") != "4" {
		t.Fatal("range", res.Header())
	}
	send("GET", file, token, "bytes=100-199", nil, 416)
	send("GET", file, token, "bytes=0-1,4-5", nil, 416)
	res = send("POST", file+"/ticket", token, "", nil, 204)
	cookies := res.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Path != file || cookies[0].MaxAge != 60 || strings.Contains(cookies[0].Value, token) {
		t.Fatal("invalid download grant")
	}
	grant := cookies[0]
	send("GET", base+"/"+second+"/mix.wav", "", "", grant, 401)
	bad := *grant
	bad.Value += "x"
	send("GET", file, "", "", &bad, 401)
	res = send("GET", file, "", "", grant, 200)
	if res.Body.String() != "abcdefghij" || !strings.HasPrefix(res.Header().Get("Content-Disposition"), "attachment") || res.Result().Cookies()[0].MaxAge != -1 {
		t.Fatal("invalid attachment")
	}
	nodes[0].Close()
	index(true)
	send("GET", file, token, "", nil, 200)
	nodes[1].Close()
	send("GET", base, token, "", nil, 503)
	t.Log("verified owner after exit, cross-tenant exclusion, pending and symlink rejection, HTTP 206/416, scoped download grant and partial SFU outage")
}
