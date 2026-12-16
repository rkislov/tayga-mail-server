// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"strings"
	"testing"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/storage"
)

func TestEWSGALHierarchyRefreshAfterRestart(t *testing.T) {
	ctx, st, u, _, _, _ := syncFixture(t)
	if err := st.PutSetting(ctx, "domain.gal."+u.DomainID, "true"); err != nil {
		t.Fatal(err)
	}
	peer, err := st.CreateUser(ctx, &storage.User{
		TenantID: u.TenantID, DomainID: u.DomainID, LocalPart: "peer+team",
		Email: "peer+team@example.com", AuthSource: "local", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := &ewsHandler{store: st}
	folder, item := galFolderID(u), galItemPrefix(u)+peer.ID
	check := func(out string, err error) *protocolNode {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		doc, err := parseProtocolXML([]byte(out))
		if err != nil || extractTag(out, "ResponseCode") != "NoError" {
			t.Fatal(out, err)
		}
		return doc
	}
	hierarchy := func(key string) *protocolNode {
		t.Helper()
		return check(h.syncEWSHierarchy(ctx, u, "<SyncFolderHierarchy><SyncState>"+key+"</SyncState></SyncFolderHierarchy>"))
	}
	items := func(key string) *protocolNode {
		t.Helper()
		return check(h.syncEWSItems(ctx, u, `<SyncFolderItems><ItemShape><BaseShape>IdOnly</BaseShape></ItemShape><SyncFolderId><FolderId Id="`+folder+`"/></SyncFolderId><SyncState>`+key+`</SyncState></SyncFolderItems>`))
	}
	onlyUpdate := func(doc *protocolNode, kind, id string) *protocolNode {
		t.Helper()
		changes := doc.find("Changes")
		update := changes.child("Update")
		if changes == nil || len(changes.Children) != 1 || update == nil || nodeAttr(update.find(kind), "Id") != id {
			t.Fatalf("expected one update for %s: %s", id, doc.render())
		}
		return update
	}
	tree := hierarchy("")
	contacts := items("")
	if contacts.find("BusinessHomePage") != nil {
		t.Fatal("unexpected chat link before upgrade")
	}

	// A new subscription already sees the new GAL. Use the existing hierarchy
	// cursor to discover the change without relying on a streaming event.
	h = &ewsHandler{store: st, mattermostEnabled: true, publicURL: "https://mail.example.com"}
	key := tree.find("SyncState").Text
	changed := hierarchy(key)
	f := onlyUpdate(changed, "FolderId", folder)
	if nodeAttr(f.find("FolderId"), "ChangeKey") == "" {
		t.Fatal("missing directory change key")
	}
	if f.find("ContactsFolder").value("FolderClass") != "IPF.Contact" || strings.Index(f.render(), "<FolderClass") > strings.Index(f.render(), "<DisplayName") {
		t.Fatal("GAL folder class must precede its display name")
	}
	if retry := hierarchy(key); retry.render() != changed.render() {
		t.Fatal("replaying the same request must not advance the cursor")
	}
	updated := items(contacts.find("SyncState").Text)
	contact := onlyUpdate(updated, "ItemId", item)
	get := check(h.getItem(ctx, u, `<GetItem><ItemId Id="`+item+`"/></GetItem>`))
	want := "https://mail.example.com/#chat?peer=peer%2Bteam%40example.com&account=alice%40example.com&peer_id=" + chat.ID(peer.ID) + "&account_id=" + chat.ID(u.ID)
	for _, response := range []*protocolNode{contact, get} {
		card := response.find("Contact")
		if card.value("BusinessHomePage") != want {
			t.Fatalf("wrong GAL contact link: %s", response.render())
		}
		requireGALChatBody(t, card.child("Body"), want, false)
	}
	// Changing just the requested body format must not re-sync the directory.
	plain := check(h.syncEWSItems(ctx, u, `<SyncFolderItems><ItemShape><BaseShape>IdOnly</BaseShape><BodyType>Text</BodyType></ItemShape><SyncFolderId><FolderId Id="`+folder+`"/></SyncFolderId><SyncState>`+updated.find("SyncState").Text+`</SyncState></SyncFolderItems>`))
	for _, idle := range []*protocolNode{hierarchy(changed.find("SyncState").Text), plain, items(plain.find("SyncState").Text)} {
		if len(idle.find("Changes").Children) != 0 {
			t.Fatalf("unchanged directory repeated an update: %s", idle.render())
		}
	}
}

func TestEWSHierarchyChangeKeyOnlyForGAL(t *testing.T) {
	for _, id := range []string{"ews-gal:viewer:domain", "personal-book"} {
		hash := func(key string) string {
			t.Helper()
			doc, err := parseProtocolXML([]byte(`<ContactsFolder><FolderId Id="` + id + `" ChangeKey="` + key + `"/><ParentFolderId Id="root"/><DisplayName>People</DisplayName><FolderClass>IPF.Contact</FolderClass></ContactsFolder>`))
			if err != nil {
				t.Fatal(err)
			}
			return ewsHierarchyHash(doc.find("ContactsFolder"))
		}
		legacy := "hierarchy-v2:" + digest(strings.Join([]string{"ContactsFolder", id, "root", "People", "IPF.Contact"}, "\x00"))
		first, second := hash("first"), hash("second")
		if id == "personal-book" {
			if first != legacy || second != legacy {
				t.Fatal("personal contacts must keep the original hierarchy hash")
			}
		} else if first == legacy || first == second {
			t.Fatal("GAL must update both legacy and current hierarchy cursors")
		}
	}
}
