// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"fmt"

	"github.com/tayga/tms/internal/storage"
)

// Keep the existing IPM root ID for cached clients. The mailbox store root
// has its own ID so EWS can address the hidden, non-IPM recovery branch.
func ewsStoreRootID(u *storage.User) string { return "ews-root:" + u.ID }

func (h *ewsHandler) isOwnedEWSRecoveryFolder(ctx context.Context, u *storage.User, id string) bool {
	mb, err := h.store.GetMailboxByID(ctx, id)
	return err == nil && mb.UserID == u.ID && isEWSRecoveryFolder(mb.Name)
}

func ewsRecoveryFolderAlias(name string) string {
	switch name {
	case ewsRecoveryRoot:
		return "recoverableitemsroot"
	case ewsRecoveryFolder:
		return "recoverableitemsdeletions"
	default:
		return ""
	}
}

func ewsMailFolderXML(id, parent, displayName string, count storage.MailboxMessageCounts, children int, distinguished string, hidden bool, recoveryNS int64) string {
	// One new folder version wakes ModifiedEvent subscribers. Individual
	// messages retain their real change keys and generate no false new mail.
	key := "0"
	if recoveryNS > 0 {
		key = digest(fmt.Sprintf("ews-folder:%s:%d", id, recoveryNS))
	}
	parentXML := ""
	if parent != "" {
		parentXML = fmt.Sprintf(`<t:ParentFolderId Id="%s"/>`, xmlEscape(parent))
	}
	properties := ""
	if hidden {
		properties = "<t:ExtendedProperty><t:ExtendedFieldURI PropertyTag=\"0x10F4\" PropertyType=\"Boolean\"/><t:Value>true</t:Value></t:ExtendedProperty>"
	}
	if distinguished != "" {
		properties += "<t:DistinguishedFolderId>" + xmlEscape(distinguished) + "</t:DistinguishedFolderId>"
	}
	return fmt.Sprintf(`<t:Folder><t:FolderId Id="%s" ChangeKey="%s"/>%s<t:FolderClass>IPF.Note</t:FolderClass><t:DisplayName>%s</t:DisplayName><t:TotalCount>%d</t:TotalCount><t:ChildFolderCount>%d</t:ChildFolderCount>%s<t:UnreadCount>%d</t:UnreadCount></t:Folder>`,
		xmlEscape(id), key, parentXML, xmlEscape(displayName), count.Total, children, properties, count.Unread)
}

func ewsFolderDescendant(parents map[string]string, id, ancestor string, deep bool) bool {
	parent := parents[id]
	for steps := 0; parent != "" && steps < len(parents); steps++ {
		if parent == ancestor {
			return true
		}
		if !deep {
			break
		}
		parent = parents[parent]
	}
	return false
}
