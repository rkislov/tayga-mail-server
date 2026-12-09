// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"strings"
	"testing"

	"github.com/tayga/tms/internal/storage"
)

func TestOutlookMailSubjectProperties(t *testing.T) {
	ctx, st, u, eas, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	inbox, err := st.EnsureMailbox(ctx, u.ID, "INBOX", "")
	if err != nil {
		t.Fatal(err)
	}
	path, size, err := h.ms.Deliver(u.Email, "INBOX", []byte("Subject: Re: Outlook test\r\n\r\nBody"))
	if err != nil {
		t.Fatal(err)
	}
	msg, err := st.InsertMessage(ctx, &storage.Message{MailboxID: inbox.ID, FilePath: path, Size: size})
	if err != nil {
		t.Fatal(err)
	}
	shape := `<m:ItemShape><t:BaseShape>IdOnly</t:BaseShape><t:AdditionalProperties><t:FieldURI FieldURI="item:Subject"/><t:ExtendedFieldURI PropertyTag="0x0E1D" PropertyType="String"/><t:ExtendedFieldURI PropertyTag="61" PropertyType="String"/></t:AdditionalProperties></m:ItemShape>`
	result := calendarSOAP(t, h, ctx, u, `<m:GetItem>`+shape+`<m:ItemIds><t:ItemId Id="`+msg.ID+`"/></m:ItemIds></m:GetItem>`)
	item := result.find("Message")
	if item == nil || item.value("Subject") != "Re: Outlook test" {
		t.Fatal(result.render())
	}
	props := map[string]string{}
	for _, prop := range item.Children {
		if prop.Name.Local == "ExtendedProperty" {
			props[nodeAttr(prop.child("ExtendedFieldURI"), "PropertyTag")] = prop.value("Value")
		}
	}
	if props["0x0E1D"] != "Outlook test" || strings.TrimSpace(props["61"]) != "Re:" {
		t.Fatalf("unexpected subject properties: %v", props)
	}
}

func TestOutlookFindAdditionalOwnedCalendars(t *testing.T) {
	ctx, st, u, eas, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	primary, err := st.GetCalendarByName(ctx, u.ID, "default")
	if err != nil {
		t.Fatal(err)
	}
	secondary, err := st.CreateCalendar(ctx, &storage.Calendar{UserID: u.ID, Name: "outlook-project", DisplayName: "Project calendar"})
	if err != nil {
		t.Fatal(err)
	}
	result := calendarSOAP(t, h, ctx, u, `<m:FindFolder Traversal="Shallow"><m:ParentFolderIds><t:DistinguishedFolderId Id="calendar"/></m:ParentFolderIds></m:FindFolder>`)
	root := result.find("RootFolder")
	if root == nil || nodeAttr(root, "TotalItemsInView") == "0" {
		t.Fatal(result.render())
	}
	for _, folder := range root.child("Folders").Children {
		if nodeAttr(folder.child("FolderId"), "Id") == secondary.ID && nodeAttr(folder.child("ParentFolderId"), "Id") == primary.ID {
			return
		}
	}
	t.Fatal("secondary calendar is missing from the primary calendar folder", result.render())
}
