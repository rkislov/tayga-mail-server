// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"slices"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/storage"
)

func TestEWSOrgDepartmentPaths(t *testing.T) {
	viewer := &storage.User{ID: "viewer", DomainID: "d", TenantID: "t", Enabled: true}
	users := []*storage.User{
		viewer,
		{ID: "peer", DomainID: "d", TenantID: "t", Enabled: true},
		{ID: "other", DomainID: "other", TenantID: "t", Enabled: true},
		{ID: "tenant", DomainID: "d", TenantID: "other", Enabled: true},
		{ID: "room", DomainID: "d", TenantID: "t", Enabled: true, AuthSource: "resource"},
		{ID: "disabled", DomainID: "d", TenantID: "t"},
	}
	groups := []*storage.DirectoryGroup{
		{ID: "team", DomainID: "d", ParentID: "hq", Name: " Разработка ", MemberIDs: []string{"peer", "other", "tenant", "room", "disabled", "unknown"}},
		{ID: "hq", DomainID: "d", Name: "Центр", ExternalID: "cn=private,dc=example", Description: "private details"},
		{ID: "project", DomainID: "d", Name: "Проект", MemberIDs: []string{"peer", "peer"}},
		{ID: "a", DomainID: "d", ParentID: "b", Name: "A", MemberIDs: []string{"peer"}},
		{ID: "b", DomainID: "d", ParentID: "a", Name: "B"},
		{ID: "foreign", DomainID: "other", Name: "Foreign", MemberIDs: []string{"peer"}},
		{ID: "orphan", DomainID: "d", ParentID: "foreign", Name: "Orphan", MemberIDs: []string{"peer"}},
	}
	want := []string{"Проект", "Центр / Разработка"}
	paths := ewsOrgDepartmentPaths(viewer, users, groups)
	if len(paths) != 4 || !slices.Equal(paths["peer"], want) || !slices.Equal(paths["group:team"], want[1:]) ||
		!slices.Equal(paths["group:hq"], []string{"Центр"}) || !slices.Equal(paths["group:project"], want[:1]) {
		t.Fatalf("unexpected department paths: %v", paths)
	}
	slices.Reverse(groups)
	depts := ewsOrgDepartmentPaths(viewer, users, groups)
	if len(depts) != 4 || !slices.Equal(depts["peer"], want) {
		t.Fatalf("unexpected department names: %v", depts)
	}
	viewer.Enabled = false
	if got := ewsOrgDepartmentPaths(viewer, users, groups); len(got) != 0 {
		t.Fatalf("disabled viewer saw %v", got)
	}
}

func TestEWSOrgDirectoryProjections(t *testing.T) {
	ctx, st, u, _, _, book := syncFixture(t)
	h := &ewsHandler{store: st}
	if err := st.PutSetting(ctx, "domain.gal."+u.DomainID, "true"); err != nil {
		t.Fatal(err)
	}
	peer, err := st.CreateUser(ctx, &storage.User{DomainID: u.DomainID, TenantID: u.TenantID, LocalPart: "peer", Email: "peer@example.com", DisplayName: "Peer", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	root, err := st.SaveDirectoryGroup(ctx, &storage.DirectoryGroup{DomainID: u.DomainID, LocalPart: "hq", Name: "Центр & филиалы"})
	if err != nil {
		t.Fatal(err)
	}
	team, err := st.SaveDirectoryGroup(ctx, &storage.DirectoryGroup{DomainID: u.DomainID, LocalPart: "team", ParentID: root.ID, Name: "Отдел <1>", MemberIDs: []string{peer.ID}})
	if err != nil {
		t.Fatal(err)
	}
	raw := "BEGIN:VCARD\r\nVERSION:3.0\r\nFN:Personal\r\nEMAIL:" + peer.Email + "\r\nEND:VCARD\r\n"
	if _, err := st.UpsertAddressObject(ctx, &storage.AddressObject{AddressBookID: book, UID: "personal", HrefName: "personal.vcf", Data: raw}); err != nil {
		t.Fatal(err)
	}
	run := func(op, body string) *protocolNode {
		t.Helper()
		out, err := h.directoryEWS(ctx, u, op, body)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := parseProtocolXML([]byte(out))
		if err != nil || doc.findValue("ResponseCode") != "NoError" {
			t.Fatal(err, out)
		}
		return doc
	}
	resolve := func(scope string, full string) *protocolNode {
		t.Helper()
		return run("ResolveNames", `<ResolveNames ReturnFullContactData="`+full+`" SearchScope="`+scope+`"><UnresolvedEntry>`+peer.Email+`</UnresolvedEntry></ResolveNames>`)
	}
	people := func(folder, query string) *protocolNode {
		t.Helper()
		return run("FindPeople", `<FindPeople><ParentFolderId><DistinguishedFolderId Id="`+folder+`"/></ParentFolderId><QueryString>`+query+`</QueryString></FindPeople>`)
	}
	want := root.Name + " / " + team.Name
	contact := resolve("ActiveDirectory", "true").find("Contact")
	persona := people("directory", peer.Email).find("Persona")
	if contact.value("Department") != want || persona.value("Department") != want {
		t.Fatalf("directory department missing, contact=%v persona=%v", contact, persona)
	}
	if strings.Index(contact.render(), "<Department") < strings.Index(contact.render(), "<ContactSource") ||
		strings.Index(persona.render(), "<Department") > strings.Index(persona.render(), "<EmailAddress") {
		t.Fatal("Department is out of schema order")
	}
	for _, doc := range []*protocolNode{
		resolve("ActiveDirectory", "false"), resolve("ContactsActiveDirectory", "true"),
		people("contacts", peer.Email), people("directory", team.Email),
	} {
		if doc.find("Department") != nil || doc.find("EmailAddress") == nil {
			t.Fatal(doc.render())
		}
	}
	if err := st.UpdateUserEnabled(ctx, peer.ID, false); err != nil {
		t.Fatal(err)
	}
	if doc := people("directory", peer.Email); doc.find("Persona") != nil {
		t.Fatal(doc.render())
	}
}

func TestEWSOrgBrowseGALFolder(t *testing.T) {
	ctx, st, u, _, _, book := syncFixture(t)
	h := &ewsHandler{store: st}
	if err := st.PutSetting(ctx, "domain.gal."+u.DomainID, "true"); err != nil {
		t.Fatal(err)
	}
	peer, err := st.CreateUser(ctx, &storage.User{DomainID: u.DomainID, TenantID: u.TenantID, LocalPart: "peer", Email: "peer@example.com", DisplayName: "Peer", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	raw := "BEGIN:VCARD\r\nVERSION:3.0\r\nFN:Private\r\nEMAIL:private@example.net\r\nEND:VCARD\r\n"
	if _, err := st.UpsertAddressObject(ctx, &storage.AddressObject{AddressBookID: book, UID: "private", HrefName: "private.vcf", Data: raw}); err != nil {
		t.Fatal(err)
	}
	browse := func(folder, offset, code string) *protocolNode {
		t.Helper()
		body := `<FindPeople><IndexedPageItemView Offset="` + offset + `" MaxEntriesReturned="1"/><ParentFolderId>` + folder + `</ParentFolderId><QueryString/></FindPeople>`
		out, err := h.directoryEWS(ctx, u, "FindPeople", body)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := parseProtocolXML([]byte(out))
		if err != nil || doc.findValue("ResponseCode") != code || strings.Contains(out, "private@example.net") || code != "NoError" && doc.find("Persona") != nil {
			t.Fatal(err, out)
		}
		return doc
	}
	folder := `<FolderId Id="` + galFolderID(u) + `"/>`
	for offset, email := range map[string]string{"0": u.Email, "1": peer.Email} {
		page := browse(folder, offset, "NoError")
		if page.findValue("TotalNumberOfPeopleInView") != "2" || page.findValue("FirstLoadedRowIndex") != offset ||
			len(page.find("People").Children) != 1 || page.find("Persona").child("EmailAddress").value("EmailAddress") != email {
			t.Fatal(page.render())
		}
	}
	browse(`<DistinguishedFolderId Id="directory"/>`, "0", "ErrorInvalidRequest")
	browse(`<FolderId Id="`+galFolderID(peer)+`"/>`, "0", "ErrorFolderNotFound")
	browse(folder, "-1", "ErrorInvalidRequest")
	if err := st.PutSetting(ctx, "domain.gal."+u.DomainID, "false"); err != nil {
		t.Fatal(err)
	}
	browse(folder, "0", "ErrorAccessDenied")
}

func TestEWSOrgDirectoryIdentities(t *testing.T) {
	ctx, st, u, _, _, _ := syncFixture(t)
	h := &ewsHandler{store: st}
	if err := st.PutSetting(ctx, "domain.gal."+u.DomainID, "true"); err != nil {
		t.Fatal(err)
	}
	team, err := st.SaveDirectoryGroup(ctx, &storage.DirectoryGroup{DomainID: u.DomainID, LocalPart: "sales", Name: "Sales", MemberIDs: []string{u.ID}})
	if err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateCalendarResource(ctx, &storage.CalendarResource{DomainID: u.DomainID, LocalPart: "room", DisplayName: "Room", Kind: "room"})
	if err != nil {
		t.Fatal(err)
	}
	entries, rooms, _, err := h.ewsDirectoryEntries(ctx, u, true)
	if err != nil || len(entries) != 3 || len(rooms) != 1 {
		t.Fatal(entries, rooms, err)
	}
	byID := map[string]directoryEntry{}
	for _, entry := range entries {
		byID[entry.galID] = entry
	}
	if emp := byID[u.ID]; emp.userID != u.ID || emp.department != team.Name || !slices.Equal(emp.paths, []string{team.Name}) {
		t.Fatal(emp)
	}
	if resource := byID[room.UserID]; resource.email != room.Email || resource.userID != "" || len(resource.paths) > 0 {
		t.Fatal(resource)
	}
	if group := byID["group:"+team.ID]; group.email != team.Email || group.userID != "" || !slices.Equal(group.paths, []string{team.Name}) {
		t.Fatal(group)
	}
	if err := st.UpdateUserEnabled(ctx, room.UserID, false); err != nil {
		t.Fatal(err)
	}
	entries, rooms, _, err = h.ewsDirectoryEntries(ctx, u, true)
	if err != nil || len(entries) != 2 || len(rooms) != 0 {
		t.Fatal(entries, rooms, err)
	}
	// Retain the caller pointer to simulate a long-lived subscription.
	if err := st.UpdateUserEnabled(ctx, u.ID, false); err != nil {
		t.Fatal(err)
	}
	if entries, rooms, links, err := h.ewsDirectoryEntries(ctx, u, true); err != nil || entries != nil || rooms != nil || links != nil {
		t.Fatal("disabled viewer retained directory access", err)
	}
}
