package flowsync

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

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
	if result.find("App") == nil {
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
	discovered := call(alice, discovery, "NoError")
	if got := discovered.find("Manifest"); got == nil || got.Text != base64.StdEncoding.EncodeToString(manifest) {
		t.Fatal("modern Outlook discovery did not return the installed manifest")
	}
	if discovered.find("Metadata") != nil {
		t.Fatal("discovery returned metadata the client excluded")
	}
	withMetadata := strings.Replace(discovery, "<m:IncludeGenericInfoData>0", "<m:IncludeGenericInfoData>true", 1)
	app := call(alice, withMetadata, "NoError").find("App")
	if app == nil || len(app.Children) != 2 || app.Children[0].Name.Space != ewsTypesNS || app.Children[0].Name.Local != "Metadata" || app.Children[0].value("AppStatus") != "0" || app.Children[1].Name.Local != "Manifest" {
		t.Fatal("modern Outlook discovery did not return app status before the manifest")
	}
	if call(bob, discovery, "NoError").find("Manifest") != nil {
		t.Fatal("modern discovery exposed another mailbox's manifest")
	}
	withoutManifest := strings.Replace(discovery, "<m:IncludeManifestData>1", "<m:IncludeManifestData>false", 1)
	if call(alice, withoutManifest, "NoError").find("Manifest") != nil {
		t.Fatal("discovery returned a manifest the client excluded")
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
	if call(bob, modern, "NoError").find("Manifest") != nil {
		t.Fatal("delegation exposed app")
	}
	call(bob, install, "NoError") // the same AppId is independent in another mailbox
	call(alice, `<m:DisableApp><m:ID>`+strings.ToUpper(id)+`</m:ID><m:DisableReason>OutlookClientPerformance</m:DisableReason></m:DisableApp>`, "NoError")
	if call(alice, modern, "NoError").find("Manifest") != nil {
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
	_, err := h.outlookAppsEWS(ctx, u, "GetAppManifests", `<GetAppManifests><ApiVersionSupported>private-secret-marker</ApiVersionSupported><SchemaVersionSupported>1.1.0.0</SchemaVersionSupported></GetAppManifests>`)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(trace)
	if strings.Contains(string(raw), "private-secret-marker") || trace.AppSchemaVersion != "1.1.0.0" || len(trace.AppRequestFields) != 2 {
		t.Fatal("unsafe or missing discovery diagnostics")
	}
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
