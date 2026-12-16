// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/tayga/tms/internal/storage"
)

// Resolve each mailbox-qualified reference independently; a batch can contain
// folders from different principals. Folder IDs never bypass access checks.
func (h *ewsHandler) getFolder(ctx context.Context, u *storage.User, body string) (string, error) {
	listing, err := h.findFolder(ctx, u)
	if err != nil {
		return "", err
	}
	doc, err := parseProtocolXML([]byte(listing))
	if err != nil {
		return "", err
	}
	folders := map[string]*protocolNode{}
	for _, f := range doc.find("Folders").Children {
		folders[nodeAttr(f.child("FolderId"), "Id")] = f
	}
	request, err := parseProtocolXML([]byte(body))
	if err != nil {
		return "", err
	}
	group := request.find("FolderIds")
	if group == nil {
		group = request.find("GetFolder")
	}
	if group == nil || len(group.Children) == 0 || len(group.Children) > 512 {
		return ewsOperationError("GetFolder", "ErrorInvalidRequest", "FolderIds required"), nil
	}
	var capabilities strings.Builder
	for _, name := range []string{"TaygaSyncVersion", "TaygaTasksVersion", "TaygaTaskRecurrenceVersion"} {
		if taygaRequestedIn(request, name) {
			capabilities.WriteString(taygaProperty(name, "1"))
		}
	}
	var out strings.Builder
	var systemFolders map[string]*protocolNode
	for _, ref := range group.Children {
		if ref.Name.Local != "FolderId" && ref.Name.Local != "DistinguishedFolderId" {
			out.WriteString(folderWriteMessage("GetFolder", "ErrorInvalidFolderId", "Invalid folder reference", ""))
			continue
		}
		id, err := h.resolveEWSFolder(ctx, u, ref.render())
		f := folders[id]
		if err == nil && id == "root:"+u.ID {
			children := 0
			for _, child := range folders {
				if nodeAttr(child.child("ParentFolderId"), "Id") == id {
					children++
				}
			}
			raw := ewsMailFolderXML(id, ewsStoreRootID(u), "Mailbox", storage.MailboxMessageCounts{}, children, "msgfolderroot", false, 0)
			parsed, _ := parseProtocolXML([]byte(raw))
			f = parsed.Children[0]
		}
		if err == nil && id == ewsStoreRootID(u) {
			raw := ewsMailFolderXML(id, "", "Root", storage.MailboxMessageCounts{}, 2, "root", false, 0)
			parsed, _ := parseProtocolXML([]byte(raw))
			f = parsed.Children[0]
		}
		if err == nil && f == nil && h.isOwnedEWSRecoveryFolder(ctx, u, id) {
			if systemFolders == nil {
				systemFolders = make(map[string]*protocolNode)
				full, err := h.findFolderTree(ctx, u, true)
				if err != nil {
					return "", err
				}
				parsed, err := parseProtocolXML([]byte(full))
				if err != nil {
					return "", err
				}
				for _, item := range parsed.find("Folders").Children {
					systemFolders[nodeAttr(item.child("FolderId"), "Id")] = item
				}
			}
			f = systemFolders[id]
		}
		if err == nil && systemFolderName(u, id) != "" && f == nil {
			raw := systemFolderXML(u, systemFolderName(u, id))
			parsed, e := parseProtocolXML([]byte(raw))
			if e == nil {
				f = parsed.Children[0]
			}
		}
		if err != nil || f == nil {
			name := nodeAttr(ref, "Id")
			if ref.Name.Local != "DistinguishedFolderId" {
				name = "FolderId"
			}
			if t := traceRequestFromContext(ctx); t != nil && len(t.EWSFolderErrors) < 32 {
				t.EWSFolderErrors = append(t.EWSFolderErrors, boundedLog(name)+":ErrorFolderNotFound")
			}
			out.WriteString(folderWriteMessage("GetFolder", "ErrorFolderNotFound", "Folder unavailable", ""))
			continue
		}
		// BaseFolderType is an XML sequence. In particular FolderClass precedes
		// DisplayName, and fields from FolderType follow the base fields.
		ordered := *f
		ordered.Children = slices.Clone(f.Children)
		slices.SortStableFunc(ordered.Children, func(a, b *protocolNode) int {
			return ewsFolderPropertyOrder(a.Name.Local) - ewsFolderPropertyOrder(b.Name.Local)
		})
		f = &ordered
		raw := ewsTypeNodeXML(f)
		if capabilities.Len() > 0 {
			at := strings.LastIndex(raw, "</")
			raw = raw[:at] + capabilities.String() + raw[at:]
		}
		out.WriteString(`<m:GetFolderResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:Folders>` + raw + `</m:Folders></m:GetFolderResponseMessage>`)
	}
	return `<m:GetFolderResponse` + ewsNamespaces + `><m:ResponseMessages>` + out.String() + `</m:ResponseMessages></m:GetFolderResponse>`, nil
}

func ewsFolderPropertyOrder(name string) int {
	order := []string{"FolderId", "ParentFolderId", "FolderClass", "DisplayName", "TotalCount", "ChildFolderCount", "ExtendedProperty", "ManagedFolderInformation", "EffectiveRights", "DistinguishedFolderId", "PolicyTag", "ArchiveTag", "PermissionSet", "UnreadCount"}
	if i := slices.Index(order, name); i >= 0 {
		return i
	}
	return len(order)
}

// Keep stable EWS prefixes on serialized type elements, including legacy clients
// that inspect qualified XML names rather than namespace-expanded names.
func ewsTypeNodeXML(n *protocolNode) string {
	var out strings.Builder
	fmt.Fprintf(&out, "<t:%s", n.Name.Local)
	for _, a := range n.Attr {
		fmt.Fprintf(&out, ` %s="%s"`, a.Name.Local, xmlEscape(a.Value))
	}
	out.WriteString(">")
	out.WriteString(xmlEscape(n.Text))
	for _, child := range n.Children {
		out.WriteString(ewsTypeNodeXML(child))
	}
	fmt.Fprintf(&out, "</t:%s>", n.Name.Local)
	return out.String()
}
