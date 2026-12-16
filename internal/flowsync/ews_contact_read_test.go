// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/storage"
)

func TestEWSContactOwnerRightsAndDirectoryIsolation(t *testing.T) {
	ctx, st, u, eas, _, book := syncFixture(t)
	trace := &requestTrace{}
	ctx = context.WithValue(ctx, traceKey{}, trace)
	h := &ewsHandler{store: st, ms: eas.ms, publicURL: "https://mail.example.com", mattermostEnabled: true}
	otherBook, err := st.CreateAddressBook(ctx, &storage.AddressBook{UserID: u.ID, Name: "extra", DisplayName: "Extra"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "domain.gal."+u.DomainID, "true"); err != nil {
		t.Fatal(err)
	}
	peer, err := st.CreateUser(ctx, &storage.User{
		TenantID: u.TenantID, DomainID: u.DomainID, LocalPart: "peer", Email: "peer@example.com",
		DisplayName: "Directory", Enabled: true, AuthSource: "local",
	})
	if err != nil {
		t.Fatal(err)
	}
	o, err := st.UpsertAddressObject(ctx, &storage.AddressObject{AddressBookID: book, UID: "mine", HrefName: "mine.vcf",
		Data: "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:mine\r\nFN:Personal\r\nEMAIL:peer@example.com\r\nNOTE:<hello> & me\r\nURL:https://example.org/a\r\nEND:VCARD\r\n"})
	if err != nil {
		t.Fatal(err)
	}
	soap := func(b string) *protocolNode {
		t.Helper()
		return calendarSOAP(t, h, ctx, u, b)
	}
	reply := soap(`<m:GetFolder><m:FolderShape><t:BaseShape>AllProperties</t:BaseShape></m:FolderShape><m:FolderIds><t:DistinguishedFolderId Id="contacts"/><t:FolderId Id="` + otherBook.ID + `"/><t:FolderId Id="` + galFolderID(u) + `"/></m:FolderIds></m:GetFolder>`)
	folders := reply.find("ResponseMessages").Children
	if len(folders) != 3 {
		t.Fatal(reply.render())
	}
	for i, id := range []string{book, otherBook.ID, galFolderID(u)} {
		f := folders[i].find("ContactsFolder")
		if f == nil || nodeAttr(f.child("FolderId"), "Id") != id || (f.value("DistinguishedFolderId") == "contacts") != (i == 0) || (f.find("EffectiveRights").value("CreateContents") == "true") != (i < 2) {
			t.Fatal(folders[i].render())
		}
	}
	reply = soap(`<m:GetItem><m:ItemShape><t:BaseShape>AllProperties</t:BaseShape></m:ItemShape><m:ItemIds><t:ItemId Id="` + o.ID + `"/><t:ItemId Id="` + galItemPrefix(u) + peer.ID + `"/></m:ItemIds></m:GetItem>`)
	cards := reply.find("ResponseMessages").Children
	if len(cards) != 2 {
		t.Fatal(reply.render())
	}
	for i, from := range []string{"Store", "ActiveDirectory"} {
		c := cards[i].find("Contact")
		if c == nil || c.value("ContactSource") != from || strings.Count(c.render(), "<EffectiveRights") != 1 {
			t.Fatal(cards[i].render())
		}
		r := c.child("EffectiveRights")
		if r.value("Read") != "true" || (r.value("Modify") == "true") != (i == 0) || (r.value("Delete") == "true") != (i == 0) {
			t.Fatal(c.render())
		}
	}
	if trace.EWSPersonalContacts != 1 || trace.EWSChatLinks != 1 {
		t.Fatalf("contact counters personal=%d chat=%d", trace.EWSPersonalContacts, trace.EWSChatLinks)
	}
	personal := cards[0].find("Contact")
	if personal.value("Body") != "<hello> & me" || personal.value("BusinessHomePage") != "https://example.org/a" || personal.value("DisplayName") != "Personal" {
		t.Fatal(personal.render())
	}
	raw := taygaRawItem(ewsContactXML(o), taygaProperty("TaygaVCard", ""), "TaygaVCard", o.Data)
	if !strings.Contains(raw, "<t:ExtendedProperty>") || strings.Index(raw, "<t:ExtendedProperty>") > strings.Index(raw, "<t:EffectiveRights>") || strings.Index(raw, "<t:EffectiveRights>") > strings.Index(raw, "<t:FileAs>") {
		t.Fatal(raw)
	}
	foreign := calendarSOAP(t, h, ctx, peer, `<m:GetItem><m:ItemIds><t:ItemId Id="`+o.ID+`"/></m:ItemIds></m:GetItem>`)
	if foreign.find("Contact") != nil || foreign.find("ResponseCode").Text != "ErrorItemNotFound" || strings.Contains(foreign.render(), "Personal") {
		t.Fatal(foreign.render())
	}
}

func TestEWSContactUpgradeRefreshesExistingCursorsOnce(t *testing.T) {
	ctx, st, u, eas, _, book := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	o, err := st.UpsertAddressObject(ctx, &storage.AddressObject{AddressBookID: book, UID: "phone", HrefName: "phone.vcf", Data: "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:phone\r\nFN:QA\r\nTEL;TYPE=CELL:+102\r\nEND:VCARD\r\n"})
	if err != nil {
		t.Fatal(err)
	}
	tree := func(token string) *protocolNode {
		return calendarSOAP(t, h, ctx, u, `<m:SyncFolderHierarchy><m:SyncState>`+token+`</m:SyncState></m:SyncFolderHierarchy>`)
	}
	items := func(token string) *protocolNode {
		return calendarSOAP(t, h, ctx, u, `<m:SyncFolderItems><m:ItemShape><t:BaseShape>AllProperties</t:BaseShape></m:ItemShape><m:SyncFolderId><t:FolderId Id="`+book+`"/></m:SyncFolderId><m:SyncState>`+token+`</m:SyncState></m:SyncFolderItems>`)
	}
	// Simulate the cached hierarchy and item snapshots from the previous release.
	resetHash := func(doc *protocolNode, folder, id, hash string) string {
		t.Helper()
		token := doc.find("SyncState").Text
		client, _, _ := strings.Cut(token, "/")
		state, err := loadCollectionState(ctx, st, u.ID, client, folder)
		if err != nil || state.Items[id] == "" {
			t.Fatal(err, doc.render())
		}
		state.Items[id] = hash
		if err := saveCollectionState(ctx, st, u.ID, client, folder, state); err != nil {
			t.Fatal(err)
		}
		return token
	}
	initial := tree("")
	f := initial.find("ContactsFolder")
	old := "hierarchy-v2:" + digest(strings.Join([]string{"ContactsFolder", book, "root:" + u.ID, f.value("DisplayName"), "IPF.Contact"}, "\x00"))
	cursor := resetHash(initial, "hierarchy", book, old)
	previous := resetHash(items(""), book, o.ID, digest("pre-upgrade card"))
	folders := tree(cursor)
	changes := items(previous)
	for _, doc := range []*protocolNode{folders, changes} {
		c := doc.find("Changes")
		if c == nil || len(c.Children) != 1 || c.child("Update") == nil || c.find("EffectiveRights") == nil {
			t.Fatal(doc.render())
		}
	}
	if nodeAttr(changes.find("ItemId"), "ChangeKey") != ewsContactChangeKey(o) || changes.find("ContactSource").Text != "Store" || changes.find("Modify").Text != "true" {
		t.Fatal(changes.render())
	}
	for _, doc := range []*protocolNode{tree(folders.find("SyncState").Text), items(changes.find("SyncState").Text)} {
		if c := doc.find("Changes"); c == nil || len(c.Children) != 0 {
			t.Fatal(doc.render())
		}
	}
	if !validEWSContactKey(o, digest("contact-v2:"+o.ETag)) || validEWSContactKey(o, digest("contact-v2:other")) || validEWSContactKey(o, o.ID) {
		t.Fatal("old contact version validation")
	}
}
