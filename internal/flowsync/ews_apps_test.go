package flowsync

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/outlookchat"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestOutlookAppsMailboxIsolationLifecycle(t *testing.T) {
	ctx, st, alice, _, _, _ := syncFixture(t)
	runOutlookAppsLifecycle(t, ctx, st, alice)
}

func TestOutlookAppsPostgresMailboxIsolation(t *testing.T) {
	st, _ := postgresfixture.Open(t)
	ctx := context.Background()
	tenant, err := st.CreateTenant(ctx, "Outlook apps")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := st.CreateDomain(ctx, tenant.ID, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	alice, err := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: "alice@example.com", LocalPart: "alice", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	runOutlookAppsLifecycle(t, ctx, st, alice)
}

func runOutlookAppsLifecycle(t *testing.T, ctx context.Context, st storage.Driver, alice *storage.User) {
	t.Helper()
	h := &ewsHandler{store: st}
	bob, err := st.CreateUser(ctx, &storage.User{TenantID: alice.TenantID, DomainID: alice.DomainID, Email: "bob@example.com", LocalPart: "bob", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile("testdata/aiagent-outlook.xml")
	if err != nil {
		t.Fatal(err)
	}
	id, err := validateOutlookManifest(manifest)
	if err != nil {
		t.Fatal(err)
	}
	install := `<m:InstallApp><m:Manifest>` + base64.StdEncoding.EncodeToString(manifest) + `</m:Manifest></m:InstallApp>`
	call := func(u *storage.User, body, code string) *protocolNode {
		t.Helper()
		result := calendarSOAP(t, h, ctx, u, body)
		if result.find("ResponseCode").Text != code {
			t.Fatal(result.render())
		}
		return result
	}
	modern := `<m:GetAppManifests><m:ApiVersionSupported>1.3</m:ApiVersionSupported><m:SchemaVersionSupported>1.1</m:SchemaVersionSupported></m:GetAppManifests>`
	call(alice, install, "NoError")
	call(alice, install, "ErrorExtensionAlreadyInstalled")
	call(alice, `<m:GetAppManifests><m:ApiVersionSupported>1.3.0.0</m:ApiVersionSupported><m:SchemaVersionSupported>1.1.0.0</m:SchemaVersionSupported></m:GetAppManifests>`, "NoError")
	h = &ewsHandler{store: st} // new handler has no process-local add-in state
	result := call(alice, modern, "NoError")
	if result.find("App") == nil || result.find("Metadata") != nil {
		t.Fatal(result.render())
	}
	decoded, err := base64.StdEncoding.DecodeString(result.find("Manifest").Text)
	if err != nil || string(decoded) != string(manifest) {
		t.Fatal("manifest changed", err)
	}
	discovery := `<m:GetAppManifests><m:ApiVersionSupported>1.14</m:ApiVersionSupported><m:SchemaVersionSupported>1.1</m:SchemaVersionSupported>` +
		`<m:IncludeAllInstalledAddIns>true</m:IncludeAllInstalledAddIns><m:IncludeEntitlementData>false</m:IncludeEntitlementData>` +
		`<m:IncludeManifestData>1</m:IncludeManifestData><m:IncludeCustomAppsData>true</m:IncludeCustomAppsData>` +
		`<m:IncludeGenericInfoData>0</m:IncludeGenericInfoData></m:GetAppManifests>`
	discovered := call(alice, discovery, "NoError").find("Apps")
	app := discovered.child("App")
	if got := app.child("Manifest"); got == nil || got.Text != base64.StdEncoding.EncodeToString(manifest) {
		t.Fatal("modern Outlook discovery did not return the installed manifest")
	}
	const types = "http://schemas.microsoft.com/exchange/services/2006/types"
	meta := app.child("Metadata")
	if len(discovered.Children) != 1 || app.Name.Space != types || len(app.Children) != 2 || meta == nil ||
		app.Children[0] != meta || meta.Name.Space != types || app.Children[1].Name.Space != types {
		t.Fatal("expected per-app metadata followed by the EWS manifest")
	}
	if len(meta.Children) != 4 || meta.value("ProductId") != id || meta.value("EnabledStatus") != "true" ||
		meta.value("ExtensionType") != "Private" || meta.value("IsMandatory") != "false" {
		t.Fatal("metadata must reflect only the private mailbox installation")
	}
	for i, field := range []string{"ProductId", "EnabledStatus", "ExtensionType", "IsMandatory"} {
		if meta.Children[i].Name.Space != types || meta.Children[i].Name.Local != field {
			t.Fatalf("unexpected AppMetadata namespace or field order at %s", field)
		}
	}
	if call(bob, discovery, "NoError").find("App") != nil {
		t.Fatal("modern discovery exposed another mailbox's installation")
	}
	withoutManifest := strings.Replace(discovery, "<m:IncludeManifestData>1", "<m:IncludeManifestData>false", 1)
	if call(alice, withoutManifest, "NoError").find("App") != nil {
		t.Fatal("discovery returned an app when the client excluded manifests")
	}
	call(alice, strings.Replace(discovery, "<m:IncludeManifestData>1", "<m:IncludeManifestData>maybe", 1), "ErrorInvalidRequest")
	result = call(alice, `<m:GetAppManifests/>`, "NoError")
	if result.find("Manifests") == nil || result.find("Apps") != nil {
		t.Fatal(result.render())
	}
	if call(bob, modern, "NoError").find("Manifest") != nil {
		t.Fatal("cross-mailbox manifest leak")
	}
	call(bob, `<m:DisableApp><m:ID>`+id+`</m:ID><m:DisableReason>NoReason</m:DisableReason></m:DisableApp>`, "ErrorExtensionNotFound")
	call(bob, `<m:UninstallApp><m:ID>`+id+`</m:ID></m:UninstallApp>`, "ErrorExtensionNotFound")
	if call(alice, modern, "NoError").find("Manifest") == nil {
		t.Fatal("foreign mutation changed owner")
	}
	if err = st.UpsertMailboxDelegate(ctx, &storage.MailboxDelegate{OwnerID: alice.ID, DelegateID: bob.ID, CanRead: true, CanManageMail: true}); err != nil {
		t.Fatal(err)
	}
	call(bob, `<m:GetAppManifests><m:Mailbox><t:EmailAddress>`+alice.Email+`</t:EmailAddress></m:Mailbox></m:GetAppManifests>`, "ErrorInvalidRequest")
	if call(bob, discovery, "NoError").find("App") != nil {
		t.Fatal("delegation exposed app")
	}
	call(bob, install, "NoError") // the same AppId is independent in another mailbox
	call(alice, `<m:DisableApp><m:ID>`+strings.ToUpper(id)+`</m:ID><m:DisableReason>OutlookClientPerformance</m:DisableReason></m:DisableApp>`, "NoError")
	if call(alice, discovery, "NoError").find("App") != nil {
		t.Fatal("disabled app still loaded")
	}
	if call(bob, modern, "NoError").find("Manifest") == nil {
		t.Fatal("owner disable changed peer")
	}
	call(alice, `<m:UninstallApp><m:ID>`+id+`</m:ID></m:UninstallApp>`, "NoError")
	call(alice, install, "NoError")
	call(alice, `<m:GetClientAccessToken/>`, "ErrorNotSupported")
	marketplace := call(alice, `<m:GetAppMarketplaceUrl/>`, "NoError")
	if !strings.HasPrefix(marketplace.find("AppMarketplaceUrl").Text, "https://") {
		t.Fatal(marketplace.render())
	}
}

func TestOutlookAppsMacDiscoveryMatchesMetadataToEachManifest(t *testing.T) {
	ctx, st, u, _, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, publicURL: "https://mail.example.test", mattermostEnabled: true}
	ai, err := os.ReadFile("testdata/aiagent-outlook.xml")
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string]string{}
	for _, raw := range [][]byte{ai, outlookchat.Manifest(h.publicURL)} {
		id, err := validateOutlookManifest(raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.InstallOutlookApp(ctx, u.ID, id, raw); err != nil {
			t.Fatal(err)
		}
		expected[id] = base64.StdEncoding.EncodeToString(raw)
	}
	const request = `<m:GetAppManifests><m:ApiVersionSupported>1.14</m:ApiVersionSupported><m:SchemaVersionSupported>1.1</m:SchemaVersionSupported>` +
		`<m:IncludeAllInstalledAddIns>false</m:IncludeAllInstalledAddIns><m:IncludeEntitlementData>true</m:IncludeEntitlementData>` +
		`<m:IncludeManifestData>true</m:IncludeManifestData><m:IncludeCustomAppsData>false</m:IncludeCustomAppsData>` +
		`<m:IncludeGenericInfoData>true</m:IncludeGenericInfoData></m:GetAppManifests>`
	check := func() {
		t.Helper()
		apps := calendarSOAP(t, h, ctx, u, request).find("Apps")
		if apps == nil || len(apps.Children) != len(expected) {
			t.Fatalf("expected %d allowed installations", len(expected))
		}
		got := map[string]string{}
		for _, app := range apps.Children {
			meta := app.child("Metadata")
			if app.Name.Local != "App" || meta == nil || len(meta.Children) != 4 {
				t.Fatal("only local app metadata should accompany the requested manifests")
			}
			got[meta.value("ProductId")] = app.value("Manifest")
		}
		if !maps.Equal(got, expected) {
			t.Fatal("each manifest must remain paired with its own mailbox installation")
		}
	}
	check()
	h.mattermostEnabled = false
	delete(expected, outlookchat.ID)
	check()
}

func TestOutlookAppsRejectInvalidRequests(t *testing.T) {
	ctx, st, u, _, _, _ := syncFixture(t)
	h := &ewsHandler{store: st}
	raw, _ := os.ReadFile("testdata/aiagent-outlook.xml")
	for _, manifest := range [][]byte{nil, []byte("<bad>"), []byte(strings.Repeat("a", maxOutlookManifest+1)), []byte(strings.Replace(string(raw), "ReadItem", "UnknownPermission", 1)), []byte(strings.ReplaceAll(string(raw), "https://ai.kislovs.ru", "http://ai.kislovs.ru")), []byte(strings.Replace(string(raw), "MailApp", "TaskPaneApp", 1)), []byte(`<!DOCTYPE a [<!ENTITY x SYSTEM "file:///etc/passwd">]><OfficeApp>&x;</OfficeApp>`)} {
		if _, err := validateOutlookManifest(manifest); err == nil {
			t.Fatal("accepted invalid manifest")
		}
	}
	for _, body := range []string{`<m:InstallApp><m:Manifest>%%%bad</m:Manifest></m:InstallApp>`, `<m:GetAppManifests><m:ApiVersionSupported>1.x</m:ApiVersionSupported></m:GetAppManifests>`, `<m:GetAppManifests><m:ApiVersionSupported>1.1</m:ApiVersionSupported><m:ApiVersionSupported>1.3</m:ApiVersionSupported></m:GetAppManifests>`, `<m:UninstallApp><m:ID>other.user.key</m:ID></m:UninstallApp>`} {
		result := calendarSOAP(t, h, ctx, u, body)
		if result.find("ResponseCode").Text == "NoError" {
			t.Fatal(result.render())
		}
	}
	r := httptest.NewRequest("POST", "/EWS/Exchange.asmx", strings.NewReader(`<GetAppManifests/>`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
	wire := `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Header><ExchangeImpersonation><ConnectingSID><PrimarySmtpAddress>other@example.com</PrimarySmtpAddress></ConnectingSID></ExchangeImpersonation></s:Header><s:Body><GetAppManifests/></s:Body></s:Envelope>`
	r = httptest.NewRequest("POST", "/EWS/Exchange.asmx", strings.NewReader(wire)).WithContext(withUser(ctx, u))
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), "ErrorAccessDenied") {
		t.Fatal(w.Body.String())
	}
}

func TestOutlookAppAutodiscoverVersionAndEndpoints(t *testing.T) {
	a := &autodiscover{publicURL: "https://mail.example.test", hostname: "mail.example.test"}
	w := httptest.NewRecorder()
	a.handlePOX(w, httptest.NewRequest("POST", "/Autodiscover/Autodiscover.xml", strings.NewReader(`<Autodiscover><Request><EMailAddress>alice@example.test</EMailAddress></Request></Autodiscover>`)))
	doc, err := parseProtocolXML(w.Body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	account := doc.find("Account")
	count := 0
	header, _ := parseProtocolXML([]byte(soapEnvelope(`<m:GetAppManifests/>`)))
	info := header.find("ServerVersionInfo")
	for _, p := range account.Children {
		if p.Name.Local != "Protocol" || (p.value("Type") != "EXCH" && p.value("Type") != "EXPR") {
			continue
		}
		count++
		v, err := strconv.ParseUint(p.value("ServerVersion"), 16, 32)
		if err != nil {
			t.Fatal(err)
		}
		for name, n := range map[string]uint64{"MajorVersion": v >> 22 & 63, "MinorVersion": v >> 16 & 63, "MajorBuildNumber": v & 32767} {
			actual, err := strconv.ParseUint(nodeAttr(info, name), 10, 32)
			if err != nil || actual != n {
				t.Fatalf("Autodiscover and EWS disagree on %s", name)
			}
		}
		if v>>22&63 != 15 || v>>16&63 < 1 {
			t.Fatal("current Outlook add-ins require Exchange 2016 compatibility")
		}
	}
	if count != 2 {
		t.Fatal("missing Exchange profiles")
	}
	for _, test := range []struct{ query, protocol, path string }{
		{"EWS", "Ews", "/EWS/Exchange.asmx"},
		{"AutodiscoverV1", "AutodiscoverV1", "/Autodiscover/Autodiscover.xml"},
		{"ActiveSync", "ActiveSync", "/Microsoft-Server-ActiveSync"},
		{"", "ActiveSync", "/Microsoft-Server-ActiveSync"},
	} {
		w := httptest.NewRecorder()
		a.handleJSON(w, httptest.NewRequest("GET", "/autodiscover/autodiscover.json?Email=alice@example.test&Protocol="+test.query, nil))
		var result struct{ Protocol, Url string }
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.Protocol != test.protocol || result.Url != a.publicURL+test.path {
			t.Fatalf("wrong endpoint for %s: %+v", test.query, result)
		}
	}
}

func TestOutlookAuthenticatedEWSServiceProbe(t *testing.T) {
	ctx, st, u, _, _, _ := syncFixture(t)
	h := &ewsHandler{store: st}
	for _, method := range []string{"GET", "HEAD"} {
		r := httptest.NewRequest(method, "/EWS/Exchange.asmx", nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 401 {
			t.Fatalf("anonymous %s: %d", method, w.Code)
		}
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r.WithContext(withUser(ctx, u)))
		if w.Code != 200 || !strings.Contains(w.Header().Get("Allow"), "POST") {
			t.Fatalf("authenticated %s: %d", method, w.Code)
		}
		if method == "HEAD" && w.Body.Len() != 0 {
			t.Fatal("HEAD returned a body")
		}
		if strings.Contains(w.Body.String(), u.Email) || strings.Contains(w.Body.String(), u.ID) {
			t.Fatal("service probe exposed mailbox data")
		}
	}
}

func TestOutlookAppDiscoveryTraceExcludesValuesOtherThanVersions(t *testing.T) {
	ctx, st, u, _, _, _ := syncFixture(t)
	h := &ewsHandler{store: st}
	trace := &requestTrace{}
	ctx = context.WithValue(ctx, traceKey{}, trace)
	_, err := h.outlookAppsEWS(ctx, u, "GetAppManifests", `<GetAppManifests><ApiVersionSupported>private-secret-marker</ApiVersionSupported><SchemaVersionSupported>1.1.0.0</SchemaVersionSupported></GetAppManifests>`, "")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(trace)
	if strings.Contains(string(raw), "private-secret-marker") || trace.AppSchemaVersion != "1.1.0.0" || len(trace.AppRequestFields) != 2 {
		t.Fatal("unsafe or missing discovery diagnostics")
	}
}

func TestOutlookAppManifestLogging(t *testing.T) {
	ctx, st, u, _, _, _ := syncFixture(t)
	var logs bytes.Buffer
	h := logRequests(slog.New(slog.NewJSONHandler(&logs, nil)), "ews", &ewsHandler{store: st}, true)
	const manifest = "<OfficeApp>private-manifest-marker</OfficeApp>"
	encoded := base64.StdEncoding.EncodeToString([]byte(manifest))
	request := func(body, code string, requested, count any) map[string]any {
		t.Helper()
		logs.Reset()
		r := httptest.NewRequest("POST", "/EWS/Exchange.asmx?password=query-secret", strings.NewReader(soapEnvelope(body)))
		r.Header.Set("Authorization", "Bearer token-secret")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r.WithContext(withUser(ctx, u)))
		if w.Code != 200 || !strings.Contains(w.Body.String(), "<m:ResponseCode>"+code+"</m:ResponseCode>") {
			t.Fatalf("expected EWS response %s", code)
		}
		for _, secret := range []string{"private-manifest-marker", encoded, "flag-secret", "query-secret", "token-secret"} {
			if strings.Contains(logs.String(), secret) {
				t.Fatal("request or protocol trace exposed private data")
			}
		}
		var fields map[string]any
		if err := json.NewDecoder(&logs).Decode(&fields); err != nil {
			t.Fatal(err)
		}
		if fields["app_manifest_requested"] != requested || fields["app_manifest_count"] != count {
			t.Fatalf("logged requested=%v count=%v, want %v and %v", fields["app_manifest_requested"], fields["app_manifest_count"], requested, count)
		}
		if count != nil && float64(strings.Count(w.Body.String(), encoded)) != count {
			t.Fatal("logged count disagrees with returned manifests")
		}
		return fields
	}

	request(`<m:GetAppManifests/>`, "NoError", true, 0.0)
	for _, id := range []string{"one", "two", "disabled"} {
		if err := st.InstallOutlookApp(ctx, u.ID, id, []byte(manifest)); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.DisableOutlookApp(ctx, u.ID, "disabled"); err != nil {
		t.Fatal(err)
	}
	request(`<m:GetAppManifests/>`, "NoError", true, 2.0)
	request(`<m:GetAppManifests><m:ApiVersionSupported>1.14</m:ApiVersionSupported></m:GetAppManifests>`, "NoError", true, 2.0)
	for _, tt := range []struct {
		flag      string
		requested bool
		count     float64
	}{{"1", true, 2}, {"true", true, 2}, {"0", false, 0}, {"false", false, 0}} {
		request(`<m:GetAppManifests><m:IncludeManifestData>`+tt.flag+`</m:IncludeManifestData></m:GetAppManifests>`, "NoError", tt.requested, tt.count)
	}
	fields := request(`<m:GetAppManifests><m:IncludeAllInstalledAddIns>1</m:IncludeAllInstalledAddIns>`+
		`<m:IncludeEntitlementData>true</m:IncludeEntitlementData><m:IncludeManifestData>true</m:IncludeManifestData>`+
		`<m:IncludeCustomAppsData>0</m:IncludeCustomAppsData><m:IncludeGenericInfoData>false</m:IncludeGenericInfoData></m:GetAppManifests>`, "NoError", true, 2.0)
	flags, _ := fields["app_discovery_flags"].(map[string]any)
	if !maps.Equal(flags, map[string]any{
		"IncludeAllInstalledAddIns": true, "IncludeEntitlementData": true, "IncludeManifestData": true,
		"IncludeCustomAppsData": false, "IncludeGenericInfoData": false,
	}) {
		t.Fatal("discovery flags must retain explicit false values and use JSON booleans")
	}
	rejected := request(`<m:GetAppManifests><m:IncludeGenericInfoData>true</m:IncludeGenericInfoData><m:IncludeManifestData>flag-secret</m:IncludeManifestData></m:GetAppManifests>`, "ErrorInvalidRequest", nil, nil)
	if rejected["app_discovery_flags"] != nil {
		t.Fatal("logged flags from an invalid request")
	}
	request(`<m:GetAppMarketplaceUrl/>`, "NoError", nil, nil)
}

func TestOutlookArchiveFolderDiscovery(t *testing.T) {
	ctx, st, u, ms, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, ms: ms.ms}
	result := calendarSOAP(t, h, ctx, u, `<m:GetFolder><m:FolderShape><t:BaseShape>Default</t:BaseShape></m:FolderShape><m:FolderIds><t:DistinguishedFolderId Id="inbox"/><t:DistinguishedFolderId Id="archive"/><t:DistinguishedFolderId Id="syncissues"/><t:DistinguishedFolderId Id="archivemsgfolderroot"/><t:DistinguishedFolderId Id="scheduled"/></m:FolderIds></m:GetFolder>`)
	group := result.find("ResponseMessages")
	want := []string{"NoError", "NoError", "NoError", "ErrorFolderNotFound", "NoError"}
	if len(group.Children) != len(want) {
		t.Fatal(result.render())
	}
	for i, r := range group.Children {
		if r.value("ResponseCode") != want[i] {
			t.Fatal(result.render())
		}
	}
	for _, name := range []string{"Archive", "Sync Issues", "Scheduled"} {
		folder, err := st.GetMailbox(ctx, u.ID, name)
		if err != nil || folder == nil {
			t.Fatalf("%s has no mailbox backing: %v", name, err)
		}
	}
	for _, i := range []int{0, 1, 2, 4} {
		folder := group.Children[i].find("Folder")
		if folder == nil || folder.Children[2].Name.Local != "FolderClass" || folder.Children[3].Name.Local != "DisplayName" {
			t.Fatalf("folder properties are not in EWS schema order: %s", result.render())
		}
	}
}

func TestOutlookAppsEmptyDiscoveryTarget(t *testing.T) {
	ctx, st, u, _, _, _ := syncFixture(t)
	h := &ewsHandler{store: st}
	for _, tc := range []struct {
		target, version string
		modern          bool
	}{
		{"", "", false}, {"2.4", "Exchange2013", false}, {"2.5", "", true}, {"2.10", "", true}, {"3.0", "", true}, {"2.5unknown", "", false}, {"", "Exchange2013_SP1", true}, {"", "Exchange2016", true},
	} {
		body := soapEnvelope(`<m:GetAppManifests xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages"/>`)
		if tc.version != "" {
			body = strings.Replace(body, "</s:Header>", `<t:RequestServerVersion xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types" Version="`+tc.version+`"/></s:Header>`, 1)
		}
		req := httptest.NewRequest("POST", "/EWS/Exchange.asmx", strings.NewReader(body))
		req.Header.Set("X-EWS-TargetVersion", tc.target)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req.WithContext(withUser(ctx, u)))
		doc, err := parseProtocolXML(w.Body.Bytes())
		if w.Code != 200 || err != nil || (doc.find("Apps") != nil) != tc.modern || (doc.find("Manifests") != nil) == tc.modern {
			t.Fatalf("target %q SOAP version %q response %s", tc.target, tc.version, w.Body.String())
		}
	}
}
