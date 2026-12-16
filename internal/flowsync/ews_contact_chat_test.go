// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/mmsettings"
	"github.com/tayga/tms/internal/storage"
)

type galCountingStore struct {
	storage.Driver
	users, classes, individual int
}

func (s *galCountingStore) ListUsersByDomain(ctx context.Context, id string) ([]*storage.User, error) {
	s.users++
	return s.Driver.ListUsersByDomain(ctx, id)
}

func (s *galCountingStore) ListServiceClasses(ctx context.Context, id string) ([]*storage.ServiceClass, error) {
	s.classes++
	return s.Driver.ListServiceClasses(ctx, id)
}

func (s *galCountingStore) GetServiceClass(ctx context.Context, id string) (*storage.ServiceClass, error) {
	s.individual++
	return s.Driver.GetServiceClass(ctx, id)
}

func requireGALChatBody(t *testing.T, body *protocolNode, want string, plain bool) {
	t.Helper()
	if body == nil || len(body.Children) != 0 {
		t.Fatal("expected a single SOAP text value for the chat body")
	}
	if plain {
		if nodeAttr(body, "BodyType") != "Text" || body.Text != "Mattermost\n"+want {
			t.Fatalf("wrong plain chat body: %s", body.render())
		}
		return
	}
	// Decode both layers. The hyperlink and the text left after stripping
	// markup must match the complete, unescaped BusinessHomePage URL.
	doc, err := parseProtocolXML([]byte(body.Text))
	if nodeAttr(body, "BodyType") != "HTML" || err != nil {
		t.Fatalf("invalid HTML chat body: %s (%v)", body.render(), err)
	}
	link := doc.find("a")
	if nodeAttr(link, "href") != want || link.Text != want || len(link.Attr) != 1 {
		t.Fatalf("wrong chat hyperlink: %s", body.render())
	}
}

func TestEWSGALChatLinks(t *testing.T) {
	ctx, st, u, _, _, book := syncFixture(t)
	count := &galCountingStore{Driver: st}
	h := &ewsHandler{store: count, mattermostEnabled: true, publicURL: "https://mail.example.com:8443/"}
	if err := st.PutSetting(ctx, "domain.gal."+u.DomainID, "true"); err != nil {
		t.Fatal(err)
	}
	noChat, err := st.CreateServiceClass(ctx, &storage.ServiceClass{TenantID: u.TenantID, Name: "No chat", Config: `{"features":{"mattermost":false}}`})
	if err != nil {
		t.Fatal(err)
	}
	create := func(local, source, class string, enabled bool) *storage.User {
		t.Helper()
		peer, err := st.CreateUser(ctx, &storage.User{
			TenantID: u.TenantID, DomainID: u.DomainID, LocalPart: local, Email: local + "@example.com",
			AuthSource: source, ServiceClassID: class, Enabled: enabled,
		})
		if err != nil {
			t.Fatal(err)
		}
		return peer
	}
	peer := create("peer+team", "ldap", "", true)
	denied := create("denied", "local", noChat.ID, true)
	create("bot", "bot", "", true)
	create("federated", "federated", "", true)
	create("inactive", "local", "", false)
	if _, err := st.CreateCalendarResource(ctx, &storage.CalendarResource{DomainID: u.DomainID, LocalPart: "board", DisplayName: "Board", Kind: "room"}); err != nil {
		t.Fatal(err)
	}
	check := func(out string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		requireXML(t, out)
		return out
	}
	want := "https://mail.example.com:8443/#chat?peer=peer%2Bteam%40example.com&account=alice%40example.com&peer_id=" + chat.ID(peer.ID) + "&account_id=" + chat.ID(u.ID)
	link := "<t:BusinessHomePage>" + xmlEscape(want) + "</t:BusinessHomePage>"
	folder := `<FolderId Id="` + galFolderID(u) + `"/>`
	item := func(peer *storage.User) string { return `<ItemId Id="` + galItemPrefix(u) + peer.ID + `"/>` }
	resolve := func(scope string, full bool, query string) string {
		t.Helper()
		attr := ""
		if full {
			attr = ` ReturnFullContactData="true"`
		}
		return check(h.directoryEWS(ctx, u, "ResolveNames", `<ResolveNames SearchScope="`+scope+`"`+attr+`><UnresolvedEntry>`+query+`</UnresolvedEntry></ResolveNames>`))
	}
	for _, out := range []string{
		check(h.findItem(ctx, u, "<FindItem>"+folder+"</FindItem>")),
		check(h.getItem(ctx, u, "<GetItem>"+item(peer)+"</GetItem>")),
		resolve("ActiveDirectory", true, "example.com"),
	} {
		if strings.Count(out, "<t:BusinessHomePage>") != 1 || !strings.Contains(out, link) || strings.Contains(out, "<t:ImAddresses>") {
			t.Fatal(out)
		}
		if pos := strings.Index(out, link); pos < strings.Index(out, "</t:EmailAddresses>") {
			t.Fatal("home page is out of schema order")
		}
		doc, err := parseProtocolXML([]byte(out))
		if err != nil {
			t.Fatal(err)
		}
		requireGALChatBody(t, doc.find("Body"), want, false)
	}
	for _, mode := range []string{"Text", "HTML", "Best"} {
		shape := "<ItemShape><BaseShape>AllProperties</BaseShape><BodyType>" + mode + "</BodyType></ItemShape>"
		for _, out := range []string{
			check(h.findItem(ctx, u, "<FindItem>"+shape+folder+"</FindItem>")),
			check(h.getItem(ctx, u, "<GetItem>"+shape+item(peer)+"</GetItem>")),
			check(h.syncEWSItems(ctx, u, "<SyncFolderItems>"+shape+"<SyncFolderId>"+folder+"</SyncFolderId></SyncFolderItems>")),
		} {
			doc, err := parseProtocolXML([]byte(out))
			if err != nil || extractTag(out, "BusinessHomePage") != want {
				t.Fatal(out, err)
			}
			requireGALChatBody(t, doc.find("Body"), want, mode == "Text")
		}
	}
	count.users, count.classes, count.individual = 0, 0, 0
	out := check(h.batchItems(ctx, u, "GetItem", "<GetItem><ItemIds>"+item(peer)+item(denied)+item(u)+"</ItemIds></GetItem>", h.getItem))
	if strings.Count(out, "</BusinessHomePage>") != 1 || strings.Count(out, "</Body>") != 1 || strings.Count(out, "</Contact>") != 3 ||
		count.users != 1 || count.classes != 1 || count.individual != 0 {
		t.Fatalf("batch reads users=%d classes=%d individual=%d, %s", count.users, count.classes, count.individual, out)
	}
	raw := "BEGIN:VCARD\r\nVERSION:4.0\r\nFN:Personal\r\nEMAIL:" + peer.Email + "\r\nURL:https://personal.example.com/\r\nIMPP:sip:original@example.com\r\nEND:VCARD\r\n"
	card, err := st.UpsertAddressObject(ctx, &storage.AddressObject{AddressBookID: book, UID: "personal", HrefName: "personal.vcf", Data: raw})
	if err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{
		check(h.getItem(ctx, u, `<GetItem><ItemId Id="`+card.ID+`"/></GetItem>`)),
		check(h.findContactItems(ctx, book)),
		resolve("ContactsActiveDirectory", true, peer.Email),
		resolve("Contacts", true, peer.Email),
		resolve("ActiveDirectory", false, peer.Email),
	} {
		if strings.Contains(out, "#chat?peer=") || !strings.Contains(out, peer.Email) {
			t.Fatal(out)
		}
	}
	cards, err := st.ListAddressObjects(ctx, book)
	if err != nil || len(cards) != 1 || cards[0].Data != raw || cards[0].ETag != card.ETag {
		t.Fatalf("changed personal address book: %v", err)
	}
	if err := st.UpdateUserServiceClass(ctx, u.ID, noChat.ID); err != nil {
		t.Fatal(err)
	}
	if out := resolve("ActiveDirectory", true, peer.Email); strings.Contains(out, "#chat?peer=") || !strings.Contains(out, peer.Email) {
		t.Fatal(out)
	}
	if err := st.PutSetting(ctx, "domain.gal."+u.DomainID, "false"); err != nil {
		t.Fatal(err)
	}
	if out := resolve("ActiveDirectory", true, peer.Email); !strings.Contains(out, "ErrorNameResolutionNoResults") {
		t.Fatal(out)
	}
}

func TestEWSGALChatRefreshAndReplay(t *testing.T) {
	ctx, st, u, _, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, publicURL: "https://mail.example.com"}
	if err := st.PutSetting(ctx, "domain.gal."+u.DomainID, "true"); err != nil {
		t.Fatal(err)
	}
	peer, err := st.CreateUser(ctx, &storage.User{TenantID: u.TenantID, DomainID: u.DomainID, LocalPart: "peer", Email: "peer@example.com", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	folder, item := galFolderID(u), galItemPrefix(u)+peer.ID
	syncItems := func(state string) string {
		t.Helper()
		out, err := h.syncEWSItems(ctx, u, `<SyncFolderItems><FolderId Id="`+folder+`"/><SyncState>`+state+`</SyncState></SyncFolderItems>`)
		if err != nil {
			t.Fatal(err)
		}
		requireXML(t, out)
		return out
	}
	snapshot := func() map[string]ewsNotificationObject {
		t.Helper()
		out, err := h.notificationSnapshot(ctx, u, &ewsSubscription{Folders: map[string]bool{folder: true}})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	first := syncItems("")
	before := snapshot()
	if strings.Contains(first, "BusinessHomePage") || !strings.Contains(first, peer.Email) {
		t.Fatal(first)
	}
	h.mattermostEnabled = true
	firstKey := extractTag(first, "SyncState")
	second := syncItems(firstKey)
	after := snapshot()
	if !strings.Contains(second, "<t:Update>") || !strings.Contains(second, "https://mail.example.com/#chat?peer=peer%40example.com&amp;account=alice%40example.com") ||
		before[item].Hash == after[item].Hash || before[folder].Key == after[folder].Key {
		t.Fatal(second)
	}
	if out := syncItems(firstKey); out != second {
		t.Fatal("unchanged replay differs", out)
	}
	scope := mmsettings.Scope{TenantID: u.TenantID, DomainID: u.DomainID}
	if err := st.PutSetting(ctx, "mattermost.policy:"+scope.Key(), `{"enabled":false}`); err != nil {
		t.Fatal(err)
	}
	if out := syncItems(firstKey); strings.Contains(out, "BusinessHomePage") || !strings.Contains(out, "ErrorInvalidSyncStateData") {
		t.Fatal("stale policy replay", out)
	}
	third := syncItems(extractTag(second, "SyncState"))
	if strings.Contains(third, "BusinessHomePage") || !strings.Contains(third, "<t:Update>") || !strings.Contains(third, peer.Email) {
		t.Fatal(third)
	}
}

func TestEWSGALChatURLAndIsolation(t *testing.T) {
	ctx, st, u, _, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, mattermostEnabled: true, publicURL: "https://mail.example.com"}
	for _, bad := range []string{"", "peer", "Contact <peer@example.com>", "a@example.com&account=bad", "someone@other.example", "a@example.com\r\nBcc: other@example.com"} {
		if url := h.contactChatURL(bad, u.Email); url != "" {
			t.Errorf("unexpected link for %q: %s", bad, url)
		}
		if url := h.contactChatURL("peer@example.com", bad); url != "" {
			t.Errorf("unexpected link for account %q: %s", bad, url)
		}
	}
	const viewerEmail = "sales&it+west@example.com"
	const peerEmail = "a&x+team@example.com"
	const expected = "https://mail.example.com/#chat?peer=a%26x%2Bteam%40example.com&account=sales%26it%2Bwest%40example.com"
	if url := h.contactChatURL(peerEmail, viewerEmail); url != expected {
		t.Fatal(url)
	}
	viewer, peer := *u, *u
	viewer.Email, peer.ID, peer.Email = viewerEmail, "peer", peerEmail
	links := h.contactChatLinks(ctx, &viewer, []*storage.User{&viewer, &peer})
	bound := expected + "&peer_id=" + chat.ID(peer.ID) + "&account_id=" + chat.ID(viewer.ID)
	if links[peer.ID] != bound {
		t.Fatal(links)
	}
	xml := chatHomePageXML(links[peer.ID])
	if !strings.Contains(xml, "&amp;account=") || extractTag(xml, "BusinessHomePage") != bound {
		t.Fatal("account must be escaped exactly once in EWS", xml)
	}
	if stale := h.contactChatLinks(ctx, u, []*storage.User{&viewer, &peer}); len(stale) != 0 {
		t.Fatal("stale viewer address linked", stale)
	}
	foreignTenant, foreignDomain := *u, *u
	foreignTenant.ID, foreignTenant.TenantID = "elsewhere", "other"
	foreignDomain.ID, foreignDomain.DomainID = "neighbor", "other"
	if links := h.contactChatLinks(ctx, u, []*storage.User{u, &foreignTenant, &foreignDomain}); len(links) != 0 {
		t.Fatal(links)
	}
	h.publicURL = "https://mail.example.com@evil.example"
	if url := h.contactChatURL("peer@example.com", u.Email); url != "" {
		t.Fatal(url)
	}
}
