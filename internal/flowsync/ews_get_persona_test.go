// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/storage"
)

func TestEWSGetPersonaDirectory(t *testing.T) {
	ctx, st, viewer, _, _, book := syncFixture(t)
	h := &ewsHandler{store: st}
	if err := st.PutSetting(ctx, "domain.gal."+viewer.DomainID, "true"); err != nil {
		t.Fatal(err)
	}
	peer, err := st.CreateUser(ctx, &storage.User{
		TenantID: viewer.TenantID, DomainID: viewer.DomainID, AuthSource: "local", Enabled: true,
		LocalPart: "peer", Email: "peer@example.com", DisplayName: "Смирнов <Иван>",
	})
	if err != nil {
		t.Fatal(err)
	}
	group, err := st.SaveDirectoryGroup(ctx, &storage.DirectoryGroup{
		DomainID: viewer.DomainID, Name: "Research & Development", LocalPart: "engineering", MemberIDs: []string{peer.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	// A personal record with the same address must not be returned from the
	// directory even if the corresponding account stops being visible.
	if _, err := st.UpsertAddressObject(ctx, &storage.AddressObject{
		AddressBookID: book, UID: "private", HrefName: "private.vcf",
		Data: "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:private\r\nFN:Private name\r\nEMAIL:" + peer.Email + "\r\nEND:VCARD\r\n",
	}); err != nil {
		t.Fatal(err)
	}

	const messages = "http://schemas.microsoft.com/exchange/services/2006/messages"
	const directory = `<m:ParentFolderId><t:DistinguishedFolderId Id="directory"/></m:ParentFolderId>`
	find := func(address string) string {
		t.Helper()
		doc := calendarSOAP(t, h, ctx, viewer, `<m:FindPeople><m:IndexedPageItemView MaxEntriesReturned="10"/>`+directory+`<m:QueryString>`+address+`</m:QueryString></m:FindPeople>`)
		id := nodeAttr(doc.find("PersonaId"), "Id")
		if id == "" || doc.find("FindPeopleResponse").value("TotalNumberOfPeopleInView") != "1" {
			t.Fatal(doc.render())
		}
		return `<m:PersonaId Id="` + id + `"/>`
	}
	get := func(u *storage.User, fields, code string) *protocolNode {
		t.Helper()
		doc := calendarSOAP(t, h, ctx, u, `<m:GetPersona>`+fields+`</m:GetPersona>`)
		body := doc.find("Body")
		msg := body.child("GetPersonaResponseMessage")
		if msg == nil || len(body.Children) != 1 || msg.Name.Space != messages || msg.value("ResponseCode") != code || msg.child("ResponseCode").Name.Space != messages || strings.Contains(doc.render(), "Private name") {
			t.Fatalf("expected standalone %s: %s", code, doc.render())
		}
		persona := msg.child("Persona")
		if code != "NoError" {
			if nodeAttr(msg, "ResponseClass") != "Error" || persona != nil || strings.Contains(doc.render(), peer.Email) {
				t.Fatal(doc.render())
			}
			return nil
		}
		if nodeAttr(msg, "ResponseClass") != "Success" || persona == nil || persona.Name.Space != messages || len(msg.Children) != 2 || msg.Children[1] != persona {
			t.Fatal(doc.render())
		}
		for _, field := range persona.Children {
			if field.Name.Space != ewsTypesNS {
				t.Fatal(doc.render())
			}
		}
		return persona
	}

	peerRef := find(peer.Email)
	groupRef := find(group.Email)
	smtp := `<m:EmailAddress><t:EmailAddress>PEER@example.com</t:EmailAddress><t:RoutingType>SMTP</t:RoutingType></m:EmailAddress>`
	for _, fields := range []string{peerRef, smtp + directory, peerRef + smtp + `<m:ParentFolderId><t:FolderId Id="` + galFolderID(viewer) + `"/></m:ParentFolderId>`} {
		p := get(viewer, fields, "NoError")
		if nodeAttr(p.child("PersonaId"), "Id") != extractAttr(peerRef, "PersonaId", "Id") || p.value("PersonaType") != "Person" ||
			p.value("DisplayName") != peer.DisplayName || p.value("Department") != group.Name || p.child("EmailAddress").value("EmailAddress") != peer.Email {
			t.Fatal(p.render())
		}
	}
	p := get(viewer, groupRef, "NoError")
	if p.value("PersonaType") != "DistributionList" || p.child("EmailAddress").value("MailboxType") != "PublicDL" || p.value("DisplayName") != group.Name {
		t.Fatal(p.render())
	}

	get(peer, peerRef, "ErrorItemNotFound")
	get(viewer, groupRef+smtp, "ErrorItemNotFound")
	get(viewer, peerRef+`<m:ParentFolderId><t:FolderId Id="`+galFolderID(peer)+`"/></m:ParentFolderId>`, "ErrorAccessDenied")
	get(viewer, peerRef+`<m:ParentFolderId><t:DistinguishedFolderId Id="directory"><t:Mailbox><t:EmailAddress>`+peer.Email+`</t:EmailAddress></t:Mailbox></t:DistinguishedFolderId></m:ParentFolderId>`, "ErrorAccessDenied")
	get(viewer, peerRef+peerRef, "ErrorInvalidRequest")
	get(viewer, `<m:PersonaId Id="broken"/>`, "ErrorInvalidIdMalformed")
	get(viewer, directory, "ErrorInvalidRequest")
	disabled := *viewer
	disabled.Enabled = false
	get(&disabled, peerRef, "ErrorItemNotFound")

	other, err := st.CreateDomain(ctx, viewer.TenantID, "other.example")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := st.CreateUser(ctx, &storage.User{
		TenantID: viewer.TenantID, DomainID: other.ID, AuthSource: "local", Enabled: true,
		LocalPart: "peer", Email: "peer@other.example", DisplayName: peer.DisplayName,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Even a correctly formed ID for this viewer cannot expose another domain.
	foreignID := ewsPersonaID(viewer, directoryEntry{email: foreign.Email})
	get(viewer, `<m:PersonaId Id="`+foreignID+`"/>`, "ErrorItemNotFound")
	get(viewer, `<m:EmailAddress><t:EmailAddress>`+foreign.Email+`</t:EmailAddress></m:EmailAddress>`, "ErrorItemNotFound")

	room, err := st.CreateCalendarResource(ctx, &storage.CalendarResource{DomainID: viewer.DomainID, LocalPart: "room5", DisplayName: "Переговорная 5", Kind: "room"})
	if err != nil {
		t.Fatal(err)
	}
	roomRef := find(room.Email)
	if p := get(viewer, roomRef, "NoError"); p.value("DisplayName") != room.DisplayName {
		t.Fatal(p.render())
	}
	room.Enabled = false
	if err := st.UpdateCalendarResource(ctx, room); err != nil {
		t.Fatal(err)
	}
	get(viewer, roomRef, "ErrorItemNotFound")

	if err := st.UpdateUserProfile(ctx, peer.ID, "Изменённое имя"); err != nil {
		t.Fatal(err)
	}
	if p := get(viewer, peerRef, "NoError"); p.value("DisplayName") != "Изменённое имя" {
		t.Fatal(p.render())
	}
	if err := st.UpdateUserEnabled(ctx, peer.ID, false); err != nil {
		t.Fatal(err)
	}
	get(viewer, peerRef, "ErrorItemNotFound")
	get(viewer, smtp, "ErrorItemNotFound")
	if err := st.PutSetting(ctx, "domain.gal."+viewer.DomainID, "false"); err != nil {
		t.Fatal(err)
	}
	get(viewer, groupRef, "ErrorItemNotFound")
}

func TestEWSGetPersonaErrors(t *testing.T) {
	ctx, st, viewer, _, _, _ := syncFixture(t)
	h := &ewsHandler{store: st}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	doc := calendarSOAP(t, h, cancelled, viewer, `<m:GetPersona><m:EmailAddress><t:EmailAddress>alice@example.com</t:EmailAddress></m:EmailAddress></m:GetPersona>`)
	if r := doc.find("Body").child("GetPersonaResponseMessage"); r.value("ResponseCode") != "ErrorInternalServerError" || r.child("Persona") != nil {
		t.Fatal(doc.render())
	}
	request, err := parseProtocolXML([]byte(`<Envelope><Header><ExchangeImpersonation/></Header><Body><GetPersona/></Body></Envelope>`))
	if err != nil {
		t.Fatal(err)
	}
	if out := h.getPersonaEWS(ctx, viewer, request); extractTag(out, "ResponseCode") != "ErrorAccessDenied" {
		t.Fatal(out)
	}
}
