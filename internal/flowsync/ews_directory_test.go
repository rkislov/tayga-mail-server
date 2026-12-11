// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"github.com/tayga/tms/internal/storage"
	"strings"
	"testing"
)

func TestEWSDirectoryIsolationAndRooms(t *testing.T) {
	ctx, st, u, _, _, _ := syncFixture(t)
	h := &ewsHandler{store: st}
	run := func(op, body string) string {
		t.Helper()
		out, e := h.directoryEWS(ctx, u, op, "<"+op+">"+body+"</"+op+">")
		if e != nil {
			t.Fatal(e)
		}
		requireXML(t, out)
		return out
	}
	if err := st.PutSetting(ctx, "domain.gal."+u.DomainID, "true"); err != nil {
		t.Fatal(err)
	}
	peer, err := st.CreateUser(ctx, &storage.User{DomainID: u.DomainID, TenantID: u.TenantID, LocalPart: "slava", Email: "slava@example.com", DisplayName: "Вячеслав Андреенко", Enabled: true, AuthSource: "local"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.CreateDomain(ctx, u.TenantID, "other.example")
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.CreateUser(ctx, &storage.User{DomainID: other.ID, TenantID: u.TenantID, LocalPart: "slava", Email: "slava@other.example", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateCalendarResource(ctx, &storage.CalendarResource{DomainID: u.DomainID, LocalPart: "room201", DisplayName: "Комната 201", Kind: "room"})
	if err != nil {
		t.Fatal(err)
	}
	out := run("ResolveNames", "<UnresolvedEntry>slava</UnresolvedEntry>")
	if !strings.Contains(out, peer.Email) || strings.Contains(out, "slava@other.example") {
		t.Fatal(out)
	}
	out = run("ResolveNames", "<UnresolvedEntry>Вячеслав</UnresolvedEntry>")
	if !strings.Contains(out, peer.Email) {
		t.Fatal(out)
	}
	out = run("ResolveNames", "<UnresolvedEntry>smtp:room201@example.com</UnresolvedEntry>")
	if !strings.Contains(out, room.Email) {
		t.Fatal(out)
	}
	peopleQuery := `<IndexedPageItemView BasePoint="Beginning" MaxEntriesReturned="10" Offset="0"/><ParentFolderId><DistinguishedFolderId Id="directory"/></ParentFolderId><QueryString>slava@example.com</QueryString>`
	out = run("FindPeople", peopleQuery)
	if !strings.Contains(out, `<m:FindPeopleResponse`) || !strings.Contains(out, `<m:ResponseCode>NoError</m:ResponseCode>`) ||
		!strings.Contains(out, `<t:PersonaId Id="`) || !strings.Contains(out, peer.Email) ||
		!strings.Contains(out, `<m:TotalNumberOfPeopleInView>1</m:TotalNumberOfPeopleInView>`) {
		t.Fatal(out)
	}
	out = run("FindPeople", strings.Replace(peopleQuery, `BasePoint="Beginning" MaxEntriesReturned="10" Offset="0"`, `MaxEntriesReturned="10"`, 1))
	if !strings.Contains(out, peer.Email) {
		t.Fatal(out)
	}
	out = run("FindPeople", strings.Replace(peopleQuery, peer.Email, "slava@other.example", 1))
	if !strings.Contains(out, `<m:TotalNumberOfPeopleInView>0</m:TotalNumberOfPeopleInView>`) {
		t.Fatal(out)
	}
	for _, scope := range []string{"ActiveDirectory", "Contacts"} {
		folders := ""
		if scope == "Contacts" {
			folders = `<ParentFolderIds><FolderId Id="` + galFolderID(u) + `"/></ParentFolderIds>`
		}
		out, err = h.directoryEWS(ctx, u, "ResolveNames", `<ResolveNames SearchScope="`+scope+`" ReturnFullContactData="true">`+folders+`<UnresolvedEntry>roo</UnresolvedEntry></ResolveNames>`)
		if err != nil || !strings.Contains(out, room.Email) || !strings.Contains(out, `PropertyTag="0x3905"`) || !strings.Contains(out, "<t:Value>7</t:Value>") {
			t.Fatal(scope, out, err)
		}
		requireXML(t, out)
	}
	lists := run("GetRoomLists", "")
	id := extractTag(lists, "EmailAddress")
	if id == "" {
		t.Fatal(lists)
	}
	out = run("GetRooms", "<RoomList><EmailAddress>"+id+"</EmailAddress></RoomList>")
	if !strings.Contains(out, room.Email) {
		t.Fatal(out)
	}
	out = run("GetRooms", "<RoomList><EmailAddress>rooms@other.example</EmailAddress></RoomList>")
	if !strings.Contains(out, "ErrorNameResolutionNoResults") {
		t.Fatal(out)
	}
	if err = st.PutSetting(ctx, "domain.gal."+u.DomainID, "false"); err != nil {
		t.Fatal(err)
	}
	if out = run("ResolveNames", "<UnresolvedEntry>slava</UnresolvedEntry>"); !strings.Contains(out, "ErrorNameResolutionNoResults") {
		t.Fatal(out)
	}
	if out = run("FindPeople", peopleQuery); strings.Contains(out, peer.Email) || !strings.Contains(out, `<m:TotalNumberOfPeopleInView>0</m:TotalNumberOfPeopleInView>`) {
		t.Fatal(out)
	}
	if out = run("GetRoomLists", ""); strings.Contains(out, id) {
		t.Fatal(out)
	}
}

func TestEWSDistributionGroupSearchAndExpansion(t *testing.T) {
	ctx, st, u, _, _, _ := syncFixture(t)
	h := &ewsHandler{store: st}
	group, err := st.SaveDirectoryGroup(ctx, &storage.DirectoryGroup{DomainID: u.DomainID, LocalPart: "engineering", Name: "Engineering", MemberIDs: []string{u.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if err = st.PutSetting(ctx, "domain.gal."+u.DomainID, "true"); err != nil {
		t.Fatal(err)
	}
	out, err := h.directoryEWS(ctx, u, "ResolveNames", "<ResolveNames><UnresolvedEntry>engineering</UnresolvedEntry></ResolveNames>")
	if err != nil || !strings.Contains(out, "<t:MailboxType>PublicDL</t:MailboxType>") || !strings.Contains(out, group.Email) {
		t.Fatal(out, err)
	}
	body := "<ExpandDL><Mailbox><EmailAddress>" + group.Email + "</EmailAddress></Mailbox></ExpandDL>"
	out, err = h.directoryEWS(ctx, u, "ExpandDL", body)
	if err != nil || !strings.Contains(out, u.Email) || !strings.Contains(out, "<m:DLExpansion ") {
		t.Fatal(out, err)
	}
	requireXML(t, out)
	if err = st.PutSetting(ctx, "domain.gal."+u.DomainID, "false"); err != nil {
		t.Fatal(err)
	}
	out, err = h.directoryEWS(ctx, u, "ExpandDL", body)
	if err != nil || strings.Contains(out, u.Email) || !strings.Contains(out, "ErrorNameResolutionNoResults") {
		t.Fatal(out, err)
	}
}
