package httpapi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"image/png"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/outlookchat"
	"github.com/tayga/tms/internal/storage"
)

func TestTaygaChatOutlookAddin(t *testing.T) {
	f := newFileFixture(t)
	f.s.cfg.Mattermost.AttachmentDirectory = filepath.Join(t.TempDir(), "attachments")
	f.s.cfg.Mattermost.Enabled = true
	const profile = "/api/v1/me/outlook-chat"
	const prefix = "/outlook/chat/"
	state := func(user int) map[string]bool {
		var got map[string]bool
		if err := json.Unmarshal(f.call(user, "GET", profile, "", 200).Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	f.call(-1, "POST", profile, "", 401)
	f.call(0, "POST", profile+"?user_id="+f.users[1], "", 400)
	f.call(0, "POST", profile, `{"manifest":"other"}`, 400)
	if !state(0)["available"] || state(0)["installed"] {
		t.Fatal("must opt in")
	}
	f.call(0, "POST", profile, "", 201)
	f.call(0, "POST", profile, "", 409)
	if !state(0)["enabled"] || state(1)["installed"] {
		t.Fatal("wrong mailbox")
	}
	xml := f.call(-1, "GET", prefix+"manifest.xml", "", 200, "X-Forwarded-Host", "other.invalid").Body.Bytes()
	if !bytes.Equal(xml, outlookchat.Manifest(f.s.cfg.HTTP.PublicURL)) || bytes.Contains(xml, []byte("other.invalid")) {
		t.Fatal("untrusted manifest origin")
	}
	apps, err := f.s.store.ListOutlookApps(t.Context(), f.users[0])
	if err != nil || len(apps) != 1 || !bytes.Equal(apps[0].Manifest, xml) {
		t.Fatalf("unexpected stored manifest: %v", err)
	}
	if !bytes.Contains(xml, []byte(`<HighResolutionIconUrl DefaultValue="https://files.example.com/outlook/chat/icon-128.png"/>`)) ||
		!bytes.Contains(xml, []byte(`id="Chat.Icon80" DefaultValue="https://files.example.com/outlook/chat/icon-80.png"`)) {
		t.Fatal("the mail store and the ribbon use different image sizes")
	}
	for _, size := range []int{16, 32, 64, 80, 128} {
		path := prefix + "icon-" + strconv.Itoa(size) + ".png"
		icon := f.call(-1, "GET", path, "", 200)
		head := f.call(-1, "HEAD", path, "", 200)
		if head.Body.Len() != 0 || head.Header().Get("Content-Length") != strconv.Itoa(icon.Body.Len()) ||
			head.Header().Get("Cache-Control") != "public, max-age=86400" || icon.Header().Get("Cache-Control") != head.Header().Get("Cache-Control") {
			t.Fatalf("Office icons must be cacheable for GET and HEAD: %s", path)
		}
		im, err := png.DecodeConfig(icon.Body)
		if err != nil || im.Width != size || im.Height != size {
			t.Fatalf("icon %d: %v", size, err)
		}
	}
	for _, name := range []string{"manifest.xml", "panel", "panel.js", "panel.css"} {
		resp := f.call(-1, "GET", prefix+name, "", 200)
		if resp.Header().Get("Referrer-Policy") != "no-referrer" || resp.Body.Len() == 0 || resp.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(name)
		}
	}
	f.call(-1, "GET", prefix+"unknown", "", 404)
	soap := `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages"><s:Body><m:GetAppManifests><m:ApiVersionSupported>1.14</m:ApiVersionSupported><m:SchemaVersionSupported>1.1</m:SchemaVersionSupported><m:IncludeManifestData>true</m:IncludeManifestData></m:GetAppManifests></s:Body></s:Envelope>`
	discover := func(user int) bool {
		resp := f.call(user, "POST", "/EWS/Exchange.asmx", soap, 200, "Content-Type", "text/xml")
		if !strings.Contains(resp.Body.String(), "NoError") {
			t.Fatalf("EWS discovery failed: %.300s", resp.Body.String())
		}
		return strings.Contains(resp.Body.String(), base64.StdEncoding.EncodeToString(xml))
	}
	if !discover(0) || discover(1) {
		t.Fatal("EWS manifests must be mailbox-scoped")
	}
	// Simulate an existing 1.0.0.0 install. Do not write to the mailbox
	// on discovery or require a profile reset to receive the new icons.
	f.call(0, "DELETE", profile, "", 200)
	old := bytes.Replace(xml, []byte("<Version>1.0.0.1</Version>"), []byte("<Version>1.0.0.0</Version>"), 1)
	old = bytes.Replace(old, []byte("icon-128.png"), []byte("icon-80.png"), 1)
	if err := f.s.store.InstallOutlookApp(t.Context(), f.users[0], outlookchat.ID, old); err != nil {
		t.Fatal(err)
	}
	if s := state(0); !s["installed"] || !s["enabled"] || s["stale"] || !discover(0) || discover(1) {
		t.Fatalf("previously installed chat unavailable: %v", s)
	}
	if stored, err := f.s.store.GetOutlookApp(t.Context(), f.users[0], outlookchat.ID); err != nil || !bytes.Equal(stored.Manifest, old) {
		t.Fatal("discovery mutated an installation")
	}
	f.call(1, "DELETE", profile, "", 200)
	if !discover(0) {
		t.Fatal("uninstalled another mailbox's command")
	}
	f.s.cfg.HTTP.PublicURL = "https://new.example.com"
	if !state(0)["stale"] || discover(0) {
		t.Fatal("stale manifest must not be offered after an origin change")
	}
	f.s.cfg.HTTP.PublicURL = "https://files.example.com"
	f.s.cfg.Mattermost.Enabled = false
	if state(0)["available"] || discover(0) {
		t.Fatal("access revoked, still discoverable")
	}
	f.call(-1, "GET", prefix+"panel", "", 404)
	f.call(1, "POST", profile, "", 403)
	f.call(0, "DELETE", profile, "", 200)
	f.s.cfg.Mattermost.Enabled = true
	if discover(0) {
		t.Fatal("EWS still offers a removed command")
	}
}

func TestOutlookChatRequiresPublicHTTPS(t *testing.T) {
	f := newFileFixture(t)
	f.s.cfg.Mattermost.AttachmentDirectory = filepath.Join(t.TempDir(), "attachments")
	f.s.cfg.Mattermost.Enabled = true
	f.s.cfg.HTTP.PublicURL = "http://insecure.example"
	f.call(-1, "GET", "/outlook/chat/manifest.xml", "", 404)
	f.call(0, "POST", "/api/v1/me/outlook-chat", "", 403)
}

func TestOutlookChatProfilePreservesConflictingManifest(t *testing.T) {
	f := newFileFixture(t)
	f.s.cfg.Mattermost.AttachmentDirectory = filepath.Join(t.TempDir(), "attachments")
	f.s.cfg.Mattermost.Enabled = true
	const profile = "/api/v1/me/outlook-chat"
	f.s.cfg.FlowSync.Enabled = false
	f.call(0, "POST", profile, "", 403)
	f.s.cfg.FlowSync.Enabled = true
	ctx, user := t.Context(), f.users[0]
	xml := outlookchat.Manifest(f.s.cfg.HTTP.PublicURL)
	conflict := bytes.ReplaceAll(xml, []byte("outlook/chat/panel"), []byte("another/panel"))
	if err := f.s.store.InstallOutlookApp(ctx, user, outlookchat.ID, conflict); err != nil {
		t.Fatal(err)
	}
	var state map[string]bool
	if err := json.Unmarshal(f.call(0, "GET", profile, "", 200).Body.Bytes(), &state); err != nil || !state["conflict"] || state["installed"] {
		t.Fatalf("wrong conflict state: %v, %v", state, err)
	}
	f.call(0, "DELETE", profile, "", 409)
	f.call(0, "POST", profile, "", 409)
	if err := f.s.store.UninstallMatchingOutlookApp(ctx, user, outlookchat.ID, xml); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("conditional uninstall: %v", err)
	}
	if app, err := f.s.store.GetOutlookApp(ctx, user, outlookchat.ID); err != nil || !bytes.Equal(app.Manifest, conflict) {
		t.Fatal("altered a different add-in")
	}
}

func TestOutlookChatWithSeparateClusterOwner(t *testing.T) {
	f := newFileFixture(t)
	f.s.cfg.Mattermost.AttachmentDirectory = filepath.Join(t.TempDir(), "attachments")
	f.s.cfg.Mattermost.Enabled = false
	f.s.cfg.Cluster.RuntimeExternalChat = true
	f.call(-1, "GET", "/outlook/chat/panel", "", 200)
	const path = "/api/v1/me/outlook-chat"
	req := httptest.NewRequest("POST", path, nil)
	req.Header.Set("Authorization", "Bearer "+f.tokens[0])
	resp := httptest.NewRecorder()
	f.s.MailHandler().ServeHTTP(resp, req)
	if resp.Code != 201 {
		t.Fatalf("mail shard returned %d: %s", resp.Code, resp.Body.String())
	}
	f.call(0, "DELETE", path, "", 200)
}

// Exercise the real FlowSync and Mattermost handlers with the same test
// mailbox. The directory and the /users API must agree on both identities.
func TestOutlookChatFromGALToDirectChannel(t *testing.T) {
	f := newFileFixture(t)
	f.s.cfg.Mattermost.Enabled = true
	f.s.cfg.Mattermost.AttachmentDirectory = filepath.Join(t.TempDir(), "attachments")
	ctx := t.Context()
	viewer, err := f.s.store.GetUserByID(ctx, f.users[0])
	if err != nil {
		t.Fatal(err)
	}
	if err = f.s.store.PutSetting(ctx, "domain.gal."+viewer.DomainID, "true"); err != nil {
		t.Fatal(err)
	}
	checkDirectory := func(enabled bool) {
		t.Helper()
		var directory struct {
			Users []struct {
				Email   string
				CanChat *bool `json:"chat_available"`
			}
		}
		if err := json.Unmarshal(f.call(0, "GET", "/api/v1/directory", "", 200).Body.Bytes(), &directory); err != nil {
			t.Fatal(err)
		}
		found := map[string]bool{}
		for _, u := range directory.Users {
			if u.CanChat == nil {
				t.Fatal("missing chat availability")
			}
			found[u.Email] = *u.CanChat
		}
		if self, ok := found[viewer.Email]; !ok || self {
			t.Fatal("unexpected own entry")
		}
		if peer, ok := found["reader@example.com"]; !ok || peer != enabled {
			t.Fatalf("peer chat availability=%v, want %v", peer, enabled)
		}
	}
	checkDirectory(true)
	f.s.cfg.Mattermost.Enabled = false
	checkDirectory(false)
	f.s.cfg.Mattermost.Enabled = true
	soap := `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages"><s:Body><m:ResolveNames SearchScope="ActiveDirectory" ReturnFullContactData="true"><m:UnresolvedEntry>reader@example.com</m:UnresolvedEntry></m:ResolveNames></s:Body></s:Envelope>`
	raw := f.call(0, "POST", "/EWS/Exchange.asmx", soap, 200, "Content-Type", "text/xml").Body.Bytes()
	var envelope struct {
		Link string `xml:"Body>ResolveNamesResponse>ResponseMessages>ResolveNamesResponseMessage>ResolutionSet>Resolution>Contact>BusinessHomePage"`
	}
	if err := xml.Unmarshal(raw, &envelope); err != nil || envelope.Link == "" {
		t.Fatalf("no link: %v %.1200s", err, raw)
	}
	link, err := url.Parse(envelope.Link)
	if err != nil || link.Scheme+"://"+link.Host != f.s.cfg.HTTP.PublicURL || link.Path != "/" || link.RawQuery != "" || !strings.HasPrefix(link.Fragment, "chat?") {
		t.Fatal(envelope.Link)
	}
	params, err := url.ParseQuery(strings.TrimPrefix(link.EscapedFragment(), "chat?"))
	if err != nil || params.Get("peer") != "reader@example.com" || params.Get("account") != viewer.Email {
		t.Fatal(params, err)
	}
	get := func(path string) string {
		var u struct{ ID string }
		if err := json.Unmarshal(f.call(0, "GET", "/api/v4/users/"+path, "", 200).Body.Bytes(), &u); err != nil || u.ID == "" {
			t.Fatal(err)
		}
		return u.ID
	}
	me := get("me")
	peer := get("email/" + url.PathEscape(params.Get("peer")))
	if me == peer || me != params.Get("account_id") || peer != params.Get("peer_id") {
		t.Fatal("directory identity mismatch")
	}
	ids := []string{me, peer}
	sort.Strings(ids)
	body, _ := json.Marshal(ids)
	var channel struct{ ID, Name, Type string }
	if err := json.Unmarshal(f.call(0, "POST", "/api/v4/channels/direct", string(body), 201).Body.Bytes(), &channel); err != nil || channel.ID == "" || channel.Type != "D" || channel.Name != strings.Join(ids, "__") {
		t.Fatal("wrong channel", channel, err)
	}
	var history struct{ Order []string }
	if err := json.Unmarshal(f.call(0, "GET", "/api/v4/channels/"+channel.ID+"/posts", "", 200).Body.Bytes(), &history); err != nil || len(history.Order) != 0 {
		t.Fatal("expected an empty conversation", err)
	}
}
