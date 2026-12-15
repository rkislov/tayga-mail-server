// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"fmt"
	"testing"
	"time"

	"github.com/tayga/tms/internal/mailsearch"
	"github.com/tayga/tms/internal/storage"
)

func TestOutlookFindItemMailQuery(t *testing.T) {
	ctx, st, user, eas, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	inbox, err := st.EnsureMailbox(ctx, user.ID, "INBOX", "")
	if err != nil {
		t.Fatal(err)
	}
	sent, err := st.EnsureMailbox(ctx, user.ID, "Sent", "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	const email = "partner@outside.example"
	for i, fixture := range []struct {
		box                     *storage.Mailbox
		from, to, subject, body string
		legacy                  bool
	}{
		{inbox, "Partner <Partner@Outside.Example>", user.Email, "Quarterly report", "Budget approved", false},
		{inbox, email, user.Email, "Legacy report", "Archived details", true},
		{inbox, "not" + email, user.Email, "Unrelated mail", "Budget discussion", false},
		{inbox, "Partner <other@outside.example>", user.Email, "Display name only", "", false},
		{sent, user.Email, "other@outside.example, Partner <" + email + ">", "Report sent", "", false},
	} {
		raw := []byte(fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\n\r\n%s", fixture.from, fixture.to, fixture.subject, fixture.body))
		path, size, err := h.ms.Deliver(user.Email, fixture.box.Name, raw)
		if err != nil {
			t.Fatal(err)
		}
		message := &storage.Message{MailboxID: fixture.box.ID, FilePath: path, Size: size, InternalDate: now.Add(time.Duration(i) * time.Minute)}
		if !fixture.legacy {
			mailsearch.ApplyHeaders(message, raw)
		}
		added, err := st.InsertMessage(ctx, message)
		if err != nil {
			t.Fatal(err)
		}
		if !fixture.legacy {
			if err := mailsearch.Index(ctx, st, added.ID, raw); err != nil {
				t.Fatal(err)
			}
		}
	}

	for _, tt := range []struct {
		name, folder, query, total, last, subject string
		offset                                    int
	}{
		{"address on first page", inbox.ID, email, "2", "false", "Legacy report", 0},
		{"address on second page", inbox.ID, email, "2", "true", "Quarterly report", 1},
		{"quoted address in Sent", sent.ID, `"` + email + `"`, "1", "true", "Report sent", 0},
		{"sender and subject", inbox.ID, `from:` + email + ` AND subject:"quarterly report"`, "1", "true", "Quarterly report", 0},
		{"recipient", sent.ID, "to:" + email, "1", "true", "Report sent", 0},
		{"sender not recipient", sent.ID, "from:" + email, "0", "true", "", 0},
		{"body phrase", inbox.ID, `"budget approved"`, "1", "true", "Quarterly report", 0},
		{"no matches", inbox.ID, "unknown@outside.example", "0", "true", "", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			wire := fmt.Sprintf(`<m:FindItem Traversal="Shallow"><m:ItemShape><t:BaseShape>IdOnly</t:BaseShape></m:ItemShape><m:IndexedPageItemView MaxEntriesReturned="1" Offset="%d" BasePoint="Beginning"/><m:SortOrder><t:FieldOrder Order="Descending"><t:FieldURI FieldURI="item:DateTimeReceived"/></t:FieldOrder></m:SortOrder><m:ParentFolderIds><t:FolderId Id="%s"/></m:ParentFolderIds><m:QueryString>%s</m:QueryString></m:FindItem>`, tt.offset, tt.folder, xmlEscape(tt.query))
			result := calendarSOAP(t, h, ctx, user, wire)
			root := result.find("RootFolder")
			if root == nil || nodeAttr(root, "TotalItemsInView") != tt.total || nodeAttr(root, "IncludesLastItemInRange") != tt.last {
				t.Fatal(result.render())
			}
			items := root.child("Items").Children
			if tt.subject == "" {
				if len(items) != 0 {
					t.Fatal(result.render())
				}
			} else if len(items) != 1 || items[0].value("Subject") != tt.subject || nodeAttr(root, "IndexedPagingOffset") != fmt.Sprint(tt.offset+1) {
				t.Fatal(result.render())
			}
		})
	}
}
