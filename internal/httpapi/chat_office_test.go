package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func chatOfficeChannel(t *testing.T, f *fileFixture) string {
	t.Helper()
	f.s.cfg.Mattermost.Enabled = true
	f.s.cfg.Mattermost.AttachmentDirectory = filepath.Join(t.TempDir(), "attachments")
	for actor := range f.users {
		f.call(actor, "GET", "/api/v4/users/me", "", 200)
	}
	var channels []struct{ ID, Name string }
	if err := json.Unmarshal(f.call(0, "GET", "/api/v4/users/me/channels", "", 200).Body.Bytes(), &channels); err != nil {
		t.Fatal(err)
	}
	for _, c := range channels {
		if c.Name == "town-square" {
			return c.ID
		}
	}
	t.Fatal("default channel not installed")
	return ""
}

func chatOfficeUpload(t *testing.T, f *fileFixture, channel, name, content string) string {
	t.Helper()
	var raw bytes.Buffer
	form := multipart.NewWriter(&raw)
	part, err := form.CreateFormFile("files", name)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write([]byte(content))
	if err = form.Close(); err != nil {
		t.Fatal(err)
	}
	upload := f.call(0, "POST", "/api/v4/files?channel_id="+channel, raw.String(), 201, "Content-Type", form.FormDataContentType())
	var result struct {
		Files []struct{ ID string } `json:"file_infos"`
	}
	if err = json.Unmarshal(upload.Body.Bytes(), &result); err != nil || len(result.Files) != 1 {
		t.Fatal(upload.Body.String(), err)
	}
	id := result.Files[0].ID
	f.call(0, "POST", "/api/v4/posts", `{"channel_id":"`+channel+`","file_ids":["`+id+`"]}`, 201)
	return id
}

func launchChatEditor(t *testing.T, f *fileFixture, actor int, id string) map[string]any {
	t.Helper()
	response := f.call(actor, "POST", "/api/v4/files/"+id+"/office", "", 200)
	var session map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	return session
}

func TestChatOfficeSharedReferencePermissionsAndRename(t *testing.T) {
	f, space, _ := newSpaceFixture(t)
	channel := chatOfficeChannel(t, f)
	mockOffice(t, f)
	ctx := context.Background()
	space.QuotaBytes = 0
	space.Groups = nil
	space, err := f.s.store.SaveFileSpace(ctx, f.users[0], space)
	if err != nil {
		t.Fatal(err)
	}
	suffix := "&owner_id=" + space.ID
	f.call(0, "PUT", "/api/v1/files/content?path=plan.odt"+suffix, "initial", 200)
	body := `{"space_id":"` + space.ID + `","path":"plan.odt","channel_id":"` + channel + `","pending_id":"retry-shared-file"}`
	for range 2 {
		f.call(0, "POST", "/api/v4/files/link", body, 204)
	}
	var posts struct {
		Posts map[string]struct {
			Files []string `json:"file_ids"`
		}
	}
	if err = json.Unmarshal(f.call(0, "GET", "/api/v4/channels/"+channel+"/posts", "", 200).Body.Bytes(), &posts); err != nil {
		t.Fatal(err)
	}
	if len(posts.Posts) != 1 {
		t.Fatal("duplicate linked post")
	}
	id := ""
	for _, post := range posts.Posts {
		if len(post.Files) > 0 {
			id = post.Files[0]
		}
	}
	if id == "" {
		t.Fatal("missing reference attachment")
	}
	route := "/api/v4/files/" + id
	f.call(1, "GET", route, "", 404)
	f.call(1, "POST", route+"/office", "", 404)
	if err = f.s.store.SetFileAccess(ctx, space.ID, "plan.odt", f.users[1], "read"); err != nil {
		t.Fatal(err)
	}
	reader := launchChatEditor(t, f, 1, id)
	editor := launchChatEditor(t, f, 0, id)
	if reader["writable"] != false || editor["writable"] != true || reader["file_id"] != editor["file_id"] {
		t.Fatal("collaboration identity or ACL")
	}
	wopi := func(session map[string]any, contents bool) string {
		path := "/wopi/files/" + session["file_id"].(string)
		if contents {
			path += "/contents"
		}
		return path + "?access_token=" + session["access_token"].(string)
	}
	f.call(-1, "POST", wopi(reader, true), "denied", 403, "X-WOPI-Override", "PUT")
	f.call(-1, "POST", wopi(editor, false), "", 200, "X-WOPI-Override", "LOCK", "X-WOPI-Lock", "collaboration")
	f.call(-1, "POST", wopi(editor, true), "saved", 200, "X-WOPI-Override", "PUT", "X-WOPI-Lock", "collaboration")
	if f.call(1, "GET", route, "", 200).Body.String() != "saved" {
		t.Fatal("link does not read live bytes")
	}
	if len(revisions(t, f.call(0, "GET", "/api/v1/files/library/versions?path=plan.odt"+suffix, "", 200))) != 1 {
		t.Fatal("no version")
	}
	if err = f.s.store.DeleteFileAccess(ctx, space.ID, "plan.odt", f.users[1]); err != nil {
		t.Fatal(err)
	}
	f.call(-1, "GET", wopi(reader, true), "", 404)
	f.call(-1, "POST", wopi(editor, false), "", 200, "X-WOPI-Override", "UNLOCK", "X-WOPI-Lock", "collaboration")
	f.call(0, "POST", "/api/v1/files/move?owner_id="+space.ID, `{"from":"plan.odt","to":"renamed.odt"}`, 200)
	f.call(0, "PUT", "/api/v1/files/content?path=plan.odt"+suffix, "different", 200)
	if f.call(0, "GET", route, "", 200).Body.String() != "saved" {
		t.Fatal("attachment followed replacement instead of original")
	}
}

func TestChatOfficeUploadedDocumentServer(t *testing.T) {
	for _, provider := range []string{"onlyoffice", "r7"} {
		t.Run(provider, func(t *testing.T) {
			f := newFileFixture(t)
			channel := chatOfficeChannel(t, f)
			id := chatOfficeUpload(t, f, channel, "plan.docx", "initial")
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("collaborative save")) }))
			defer server.Close()
			previous := officeHTTPClient
			officeHTTPClient = server.Client()
			defer func() { officeHTTPClient = previous }()
			f.s.cfg.Files.OfficeURL = server.URL
			f.s.cfg.Files.OfficeProvider = provider
			f.s.cfg.Files.OfficeJWTSecret = documentTestSecret
			configs := []map[string]any{}
			for _, actor := range []int{0, 1} {
				session := launchChatEditor(t, f, actor, id)
				if session["provider"] != provider || session["writable"] != true {
					t.Fatal("editor not writable")
				}
				endpoint, _ := url.Parse(session["url"].(string))
				html := f.call(-1, "GET", endpoint.RequestURI(), "", 200).Body.String()
				match := regexp.MustCompile(`const config=(.*);config.events=`).FindStringSubmatch(html)
				var cfg map[string]any
				if len(match) != 2 || json.Unmarshal([]byte(match[1]), &cfg) != nil {
					t.Fatal("invalid editor config")
				}
				configs = append(configs, cfg)
			}
			first, second := configs[0]["document"].(map[string]any), configs[1]["document"].(map[string]any)
			if first["key"] != second["key"] || first["url"] == second["url"] {
				t.Fatal("shared key or per-user access failed")
			}
			callbackFor(t, f, configs[1], 6, server.URL+"/saved", 200)
			route := "/api/v4/files/" + id
			if f.call(0, "GET", route, "", 200).Body.String() != "collaborative save" {
				t.Fatal("modified attachment missing")
			}
			if !strings.Contains(f.call(0, "GET", route+"/info", "", 200).Body.String(), `"size":18`) {
				t.Fatal("stale attachment metadata")
			}
			versions, err := f.s.fileRevisions(chatOfficeOwner(id), "versions", "plan.docx")
			if err != nil || len(versions) != 1 {
				t.Fatal(versions, err)
			}
			_, err = f.s.store.DB().Exec("DELETE FROM chat_members WHERE channel_id=? AND user_id=?", channel, f.users[1])
			if err != nil {
				t.Fatal(err)
			}
			endpoint, _ := url.Parse(second["url"].(string))
			f.call(-1, "GET", endpoint.RequestURI(), "", 401)
		})
	}
}
