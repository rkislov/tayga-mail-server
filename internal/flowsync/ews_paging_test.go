// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"fmt"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

func TestOutlookFindItemMailPaging(t *testing.T) {
	ctx, st, user, eas, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	inbox, err := st.EnsureMailbox(ctx, user.ID, "INBOX", "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i := 1; i <= 3; i++ {
		subject := fmt.Sprintf("Message %d", i)
		path, size, err := h.ms.Deliver(user.Email, "INBOX", []byte("Subject: "+subject+"\r\n\r\nBody"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.InsertMessage(ctx, &storage.Message{MailboxID: inbox.ID, FilePath: path, Size: size, Subject: subject, InternalDate: now.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		offset, next  int
		last, subject string
	}{{0, 1, "false", "Message 3"}, {1, 2, "false", "Message 2"}, {2, 3, "true", "Message 1"}} {
		wire := fmt.Sprintf(`<FindItem><IndexedPageItemView MaxEntriesReturned="1" Offset="%d" BasePoint="Beginning"/><SortOrder><FieldOrder Order="Descending"><FieldURI FieldURI="item:DateTimeReceived"/></FieldOrder></SortOrder><ParentFolderIds><FolderId Id="%s"/></ParentFolderIds></FindItem>`, tt.offset, inbox.ID)
		result, err := h.findItem(ctx, user, wire)
		if err != nil {
			t.Fatal(err)
		}
		content, err := parseProtocolXML([]byte(result))
		if err != nil {
			t.Fatal(err)
		}
		root := content.find("RootFolder")
		if nodeAttr(root, "TotalItemsInView") != "3" || nodeAttr(root, "IndexedPagingOffset") != fmt.Sprint(tt.next) ||
			nodeAttr(root, "IncludesLastItemInRange") != tt.last || len(root.child("Items").Children) != 1 || root.find("Subject").Text != tt.subject {
			t.Fatalf("page %d: %s", tt.offset, result)
		}
	}
}
