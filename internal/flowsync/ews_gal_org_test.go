// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"strings"
	"testing"

	"github.com/tayga/tms/internal/storage"
)

func TestEWSGALOrganizationInContacts(t *testing.T) {
	ctx, st, u, eas, _, book := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms, mattermostEnabled: true, publicURL: "https://mail.example.test"}
	gal := galFolderID(u)
	toggle := func(on string) {
		t.Helper()
		if err := st.PutSetting(ctx, "domain.gal."+u.DomainID, on); err != nil {
			t.Fatal(err)
		}
	}
	run := func(operation string) *protocolNode {
		t.Helper()
		return calendarSOAP(t, h, ctx, u, operation)
	}
	get := `<m:GetFolder><m:FolderIds><t:DistinguishedFolderId Id="contacts"/><t:DistinguishedFolderId Id="directory"/></m:FolderIds></m:GetFolder>`
	browse := `<m:FindFolder Traversal="Shallow"><m:ParentFolderIds><t:DistinguishedFolderId Id="contacts"/></m:ParentFolderIds></m:FindFolder>`
	hierarchy := func(token string) *protocolNode {
		return run(`<m:SyncFolderHierarchy><m:SyncState>` + token + `</m:SyncState></m:SyncFolderHierarchy>`)
	}
	toggle("false")
	original := hierarchy("").find("SyncState").Text
	if f := run(get); f.find("ContactsFolder").value("ChildFolderCount") != "0" || !strings.Contains(f.render(), "ErrorFolderNotFound") {
		t.Fatal(f.render())
	}
	toggle("true")
	save := func(g *storage.DirectoryGroup) *storage.DirectoryGroup {
		t.Helper()
		g, err := st.SaveDirectoryGroup(ctx, g)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	top := save(&storage.DirectoryGroup{DomainID: u.DomainID, Name: "Розница & сервис", LocalPart: "retail"})
	sub := save(&storage.DirectoryGroup{DomainID: u.DomainID, Name: "Отдел <7>", LocalPart: "office7", ParentID: top.ID, MemberIDs: []string{u.ID}})
	if f := run(get).find("ResponseMessages").Children; len(f) != 2 || f[0].find("ContactsFolder").value("ChildFolderCount") != "1" || nodeAttr(f[1].find("FolderId"), "Id") != gal {
		t.Fatal("Folder discovery failed")
	}
	f := run(browse).find("RootFolder")
	if nodeAttr(f, "TotalItemsInView") != "1" || nodeAttr(f.find("ParentFolderId"), "Id") != book || nodeAttr(f.find("FolderId"), "Id") != gal || f.find("EffectiveRights").value("CreateContents") != "false" {
		t.Fatal(f.render())
	}
	changed := hierarchy(original)
	if nodeAttr(changed.find("Create").find("FolderId"), "Id") != gal || nodeAttr(changed.find("Update").find("FolderId"), "Id") != book {
		t.Fatal(changed.render())
	}
	syncItems := func(token string) *protocolNode {
		return run(`<m:SyncFolderItems><m:SyncFolderId><t:DistinguishedFolderId Id="directory"/></m:SyncFolderId><m:SyncState>` + token + `</m:SyncState></m:SyncFolderItems>`)
	}
	initial := syncItems("")
	path := top.Name + " / " + sub.Name
	check := func(id string) *protocolNode {
		t.Helper()
		item := run(`<m:GetItem><m:ItemIds><t:ItemId Id="` + galItemPrefix(u) + id + `"/></m:ItemIds></m:GetItem>`).find("Contact")
		if item == nil || item.value("ContactSource") != "ActiveDirectory" || item.find("EffectiveRights").value("Modify") != "false" || nodeAttr(item.child("ParentFolderId"), "Id") != gal || !strings.Contains(item.value("Body"), "https://mail.example.test/#organization") {
			t.Fatal("missing directory item or links", id)
		}
		cats := item.child("Categories").Children
		if len(cats) < 2 || cats[0].Text != galDisplayName || cats[len(cats)-1].Text != "Оргструктура / "+path {
			t.Fatal(item.render())
		}
		return item
	}
	if c := check(u.ID); c.value("Department") != path {
		t.Fatal(c.render())
	}
	if c := check("group:" + sub.ID); c.find("EmailAddresses").child("Entry").Text != "office7@example.com" || c.child("BusinessHomePage") != nil {
		t.Fatal(c.render())
	}
	filtered := run(`<m:FindItem><m:Restriction><t:Contains ContainmentMode="Substring" ContainmentComparison="IgnoreCase"><t:FieldURI FieldURI="contacts:Department"/><t:Constant Value="ОТДЕЛ"/></t:Contains></m:Restriction><m:ParentFolderIds><t:DistinguishedFolderId Id="directory"/></m:ParentFolderIds></m:FindItem>`)
	if nodeAttr(filtered.find("RootFolder"), "TotalItemsInView") != "1" || filtered.find("Contact").value("Department") != path {
		t.Fatal(filtered.render())
	}
	category := run(`<m:FindItem><m:Restriction><t:IsEqualTo><t:FieldURI FieldURI="item:Categories"/><t:FieldURIOrConstant><t:Constant Value="Подразделения"/></t:FieldURIOrConstant></t:IsEqualTo></m:Restriction><m:ParentFolderIds><t:FolderId Id="` + gal + `"/></m:ParentFolderIds></m:FindItem>`)
	if nodeAttr(category.find("RootFolder"), "TotalItemsInView") != "2" {
		t.Fatal(category.render())
	}
	top.Name = "Новое имя"
	save(top)
	update := syncItems(initial.find("SyncState").Text)
	if !strings.Contains(update.render(), top.Name) || update.find("Update") == nil || update.find("Create") != nil || update.find("Changes").child("Delete") != nil {
		t.Fatal(update.render())
	}
	if idle := syncItems(update.find("SyncState").Text); len(idle.find("Changes").Children) != 0 {
		t.Fatal(idle.render())
	}
	if cards, err := st.ListAddressObjects(ctx, book); err != nil || len(cards) != 0 {
		t.Fatal("virtual contacts leaked into personal book")
	}
	toggle("false")
	if replay := hierarchy(original); replay.find("Create") != nil || replay.find("ResponseCode").Text != "ErrorInvalidSyncStateData" {
		t.Fatal(replay.render())
	}
	if hidden := hierarchy(changed.find("SyncState").Text); nodeAttr(hidden.find("Changes").child("Delete").find("FolderId"), "Id") != gal || hidden.find("Update").find("ContactsFolder").value("ChildFolderCount") != "0" {
		t.Fatal(hidden.render())
	}
}
