// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"fmt"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

func TestEWSOutlookRecoveryUsesSystemHierarchy(t *testing.T) {
	ctx, st, u, eas, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	deletions, err := h.recoveryMailbox(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	root, err := st.GetMailbox(ctx, u.ID, ewsRecoveryRoot)
	if err != nil {
		t.Fatal(err)
	}
	deletedFolder, err := st.EnsureMailbox(ctx, u.ID, ewsRecoveryFolder+"/Test folder", "")
	if err != nil {
		t.Fatal(err)
	}
	get := func(body string) *protocolNode { return calendarSOAP(t, h, ctx, u, body) }
	find := func(alias, traversal string) *protocolNode {
		return get(fmt.Sprintf("<m:FindFolder Traversal='%s'><m:ParentFolderIds><t:DistinguishedFolderId Id='%s'/></m:ParentFolderIds></m:FindFolder>", traversal, alias))
	}
	folders := func(doc *protocolNode) map[string]*protocolNode {
		dst := map[string]*protocolNode{}
		for _, folder := range doc.find("Folders").Children {
			dst[nodeAttr(folder.child("FolderId"), "Id")] = folder
		}
		return dst
	}

	normal := folders(find("msgfolderroot", "Deep"))
	for _, box := range []*storage.Mailbox{root, deletions, deletedFolder} {
		if normal[box.ID] != nil {
			t.Fatalf("recovery folder %q is part of the ordinary mailbox", box.Name)
		}
	}
	inbox, err := st.GetMailbox(ctx, u.ID, "INBOX")
	if err != nil || normal[inbox.ID] == nil {
		t.Fatalf("ordinary mailbox lost Inbox: %v", err)
	}

	system := folders(find("root", "Shallow"))
	if len(system) != 2 || system[root.ID] == nil || system["root:"+u.ID] == nil {
		t.Fatal("store root must contain both branches")
	}
	if nodeAttr(system[root.ID].child("ParentFolderId"), "Id") != ewsStoreRootID(u) {
		t.Fatal("recovery branch has the wrong parent")
	}

	direct := get(fmt.Sprintf("<m:GetFolder><m:FolderIds><t:DistinguishedFolderId Id='recoverableitemsdeletions'/><t:FolderId Id='%s'/></m:FolderIds></m:GetFolder>", deletions.ID))
	responses := direct.find("ResponseMessages").Children
	if len(responses) != 2 || responses[0].value("ResponseCode") != "NoError" || responses[1].value("ResponseCode") != "NoError" {
		t.Fatalf("both recovery references must succeed: %s", direct.render())
	}
	if f := direct.find("Folder"); nodeAttr(f.child("FolderId"), "Id") != deletions.ID ||
		nodeAttr(f.child("ParentFolderId"), "Id") != root.ID ||
		f.value("DistinguishedFolderId") != "recoverableitemsdeletions" ||
		nodeAttr(f.find("ExtendedFieldURI"), "PropertyTag") != "0x10F4" ||
		f.find("ExtendedProperty").value("Value") != "true" {
		t.Fatalf("incorrect recoverable folder metadata: %s", f.render())
	}
	recoveryTree := folders(find("recoverableitemsroot", "Deep"))
	if len(recoveryTree) != 2 || recoveryTree[deletions.ID] == nil || recoveryTree[deletedFolder.ID] == nil {
		t.Fatal("explicit recovery traversal must include both levels")
	}

	client, key := "ews:"+storage.NewID(), storage.NewID()
	old := collectionState{Key: key, Items: map[string]string{
		root.ID: "legacy", deletions.ID: "legacy", deletedFolder.ID: "legacy",
	}}
	if err = saveCollectionState(ctx, st, u.ID, client, "hierarchy", old); err != nil {
		t.Fatal(err)
	}
	sync := get(fmt.Sprintf("<m:SyncFolderHierarchy><m:SyncFolderId><t:DistinguishedFolderId Id='msgfolderroot'/></m:SyncFolderId><m:SyncState>%s/%s</m:SyncState></m:SyncFolderHierarchy>", client, key))
	removed := map[string]bool{}
	for _, change := range sync.find("Changes").Children {
		if change.Name.Local == "Delete" {
			removed[nodeAttr(change.child("FolderId"), "Id")] = true
		}
	}
	if len(removed) != 3 || !removed[root.ID] || !removed[deletions.ID] || !removed[deletedFolder.ID] {
		t.Fatalf("existing client did not receive removal of the old listing: %v", removed)
	}
	if _, err := st.GetMailboxByID(ctx, deletions.ID); err != nil {
		t.Fatalf("hierarchy notification changed the stored folder: %v", err)
	}

	// Explicit recovery synchronization keeps its own scope and can still see
	// deleted subfolders without updating the ordinary mailbox hierarchy.
	sync = get("<m:SyncFolderHierarchy><m:SyncFolderId><t:DistinguishedFolderId Id='recoverableitemsroot'/></m:SyncFolderId></m:SyncFolderHierarchy>")
	if changes := sync.find("Changes").Children; len(changes) != 2 ||
		nodeAttr(changes[0].child("Folder").child("FolderId"), "Id") != deletions.ID ||
		nodeAttr(changes[1].child("Folder").child("FolderId"), "Id") != deletedFolder.ID {
		t.Fatalf("unexpected recovery synchronization: %s", sync.render())
	}
}

func TestEWSOutlookRecoverableHardDeleteDoesNotMoveToTrash(t *testing.T) {
	ctx, st, u, eas, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	recovery, err := h.recoveryMailbox(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	inbox, err := st.EnsureMailbox(ctx, u.ID, "INBOX", "")
	if err != nil {
		t.Fatal(err)
	}
	makeMessage := func() *storage.Message {
		t.Helper()
		path, _, err := eas.ms.Deliver(u.Email, "INBOX", []byte("Subject: Synthetic purge test\r\n\r\nAcceptance fixture"))
		if err != nil {
			t.Fatal(err)
		}
		msg, err := st.InsertMessage(ctx, &storage.Message{MailboxID: inbox.ID, FilePath: path, InternalDate: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	dispose := func(msg *storage.Message, mode string) {
		t.Helper()
		doc := calendarSOAP(t, h, ctx, u, fmt.Sprintf("<m:DeleteItem DeleteType='%s'><m:ItemIds><t:ItemId Id='%s'/></m:ItemIds></m:DeleteItem>", mode, msg.ID))
		if doc.findValue("ResponseCode") != "NoError" {
			t.Fatalf("delete failed: %s", doc.render())
		}
	}

	purge, restore := makeMessage(), makeMessage()
	dispose(purge, "SoftDelete")
	dispose(restore, "SoftDelete")
	found := calendarSOAP(t, h, ctx, u, "<m:FindItem><m:ParentFolderIds><t:DistinguishedFolderId Id='recoverableitemsdeletions'/></m:ParentFolderIds></m:FindItem>")
	if items := found.find("Items"); items == nil || len(items.Children) != 2 {
		t.Fatalf("explicit recovery listing did not find both items: %s", found.render())
	}

	dispose(purge, "HardDelete")
	if _, err := st.GetMessageByID(ctx, purge.ID); err != storage.ErrNotFound {
		t.Fatalf("purged item still present: %v", err)
	}
	if _, err := eas.ms.Read(purge.FilePath); err == nil {
		t.Fatal("purged item body still present")
	}
	remaining, err := st.GetMessageByID(ctx, restore.ID)
	if err != nil || remaining.MailboxID != recovery.ID {
		t.Fatalf("purging one item changed its neighbor: %v", err)
	}
	doc := calendarSOAP(t, h, ctx, u, fmt.Sprintf("<m:MoveItem><m:ToFolderId><t:DistinguishedFolderId Id='inbox'/></m:ToFolderId><m:ItemIds><t:ItemId Id='%s'/></m:ItemIds></m:MoveItem>", restore.ID))
	if doc.findValue("ResponseCode") != "NoError" {
		t.Fatalf("explicit restore failed: %s", doc.render())
	}
	restored, err := st.GetMessageByID(ctx, restore.ID)
	if err != nil || restored.MailboxID != inbox.ID {
		t.Fatalf("restore chose wrong folder: %v", err)
	}
}
