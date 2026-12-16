// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/tayga/tms/internal/outlookchat"
	"github.com/tayga/tms/internal/storage"
)

// A virtual, read-only address book makes the directory browsable in clients
// which only show mailbox folders in People. No copies enter personal contacts.
func galFolderID(u *storage.User) string   { return "ews-gal:" + u.ID + ":" + u.DomainID }
func galItemPrefix(u *storage.User) string { return "ews-gal-item:" + u.ID + ":" }

const galDisplayName = "Общий адресный список (GAL)"

const galReadRights = `<t:EffectiveRights><t:CreateAssociated>false</t:CreateAssociated><t:CreateContents>false</t:CreateContents><t:CreateHierarchy>false</t:CreateHierarchy><t:Delete>false</t:Delete><t:Modify>false</t:Modify><t:Read>true</t:Read></t:EffectiveRights>`

func (h *ewsHandler) galEnabled(ctx context.Context, u *storage.User) (bool, error) {
	return domainGALEnabled(ctx, h.store, u)
}

func domainGALEnabled(ctx context.Context, store storage.Driver, u *storage.User) (bool, error) {
	v, _, err := store.GetSetting(ctx, "domain.gal."+u.DomainID)
	return v == "true", err
}

// Only virtual, read-only contacts carry the link. The underlying card is
// unchanged, including for consumers such as ActiveSync directory search.
type galContact struct {
	*storage.AddressObject
	chatURL, orgURL string
	categories      []string
}

type galSnapshotKey struct{ viewer *storage.User }

// Batch GetItem, stream polling and sync may each read the same directory
// multiple times. Share only within a single operation for this viewer.
func (h *ewsHandler) withGALSnapshot(ctx context.Context, u *storage.User) context.Context {
	load := sync.OnceValues(func() ([]galContact, error) { return h.galContacts(ctx, u) })
	return context.WithValue(ctx, galSnapshotKey{u}, load)
}

func galChangeKey(items []galContact) string {
	var hashes strings.Builder
	for _, item := range items {
		hashes.WriteString(item.ID + item.ETag)
	}
	return digest(hashes.String())
}

func (h *ewsHandler) galContacts(ctx context.Context, u *storage.User) ([]galContact, error) {
	if load, ok := ctx.Value(galSnapshotKey{u}).(func() ([]galContact, error)); ok {
		return load()
	}
	entries, _, chatLinks, err := h.ewsDirectoryEntries(ctx, u, true)
	if err != nil {
		return nil, err
	}
	if entries == nil {
		return nil, storage.ErrUnauthorized
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		return strings.ToLower(a.name+"\x00"+a.email) < strings.ToLower(b.name+"\x00"+b.email)
	})
	origin := outlookchat.Origin(h.publicURL)
	out := make([]galContact, 0, len(entries))
	for _, peer := range entries {
		if peer.galID == "" {
			continue
		}
		categories := []string{galDisplayName}
		if peer.kind == "PublicDL" {
			categories = append(categories, "Подразделения")
		}
		for _, path := range peer.paths {
			categories = append(categories, "Оргструктура / "+path)
		}
		organization := ""
		if origin != "" && (len(peer.paths) > 0 || peer.kind == "PublicDL") {
			organization = origin + "/#organization"
		}
		data := buildVCARD(peer.galID, map[string]string{
			"FileAs": peer.name, "Email1Address": peer.email, "Department": peer.department,
		})
		link := chatLinks[peer.userID]
		version := strings.Join(append([]string{"gal-v4", data, link, organization}, categories...), "\x00")
		card := &storage.AddressObject{ID: galItemPrefix(u) + peer.galID, AddressBookID: galFolderID(u), UID: peer.galID, Data: data, ETag: digest(version)}
		out = append(out, galContact{AddressObject: card, chatURL: link, orgURL: organization, categories: categories})
	}
	return out, nil
}

func galContactXML(o galContact, plain bool) string {
	v := ewsContactValues(o.Data)
	v["BusinessHomePage"] = o.chatURL
	return renderEWSContact(o.AddressObject, v, directoryContactBodyXML(o.chatURL, o.orgURL, plain), true, o.categories...)
}

func (h *ewsHandler) galFolderXML(ctx context.Context, u *storage.User, parent string) (string, error) {
	enabled, err := h.galEnabled(ctx, u)
	if err != nil || !enabled {
		return "", err
	}
	items, err := h.galContacts(ctx, u)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`<t:ContactsFolder><t:FolderId Id="%s" ChangeKey="%s"/><t:ParentFolderId Id="%s"/><t:FolderClass>IPF.Contact</t:FolderClass><t:DisplayName>%s</t:DisplayName><t:TotalCount>%d</t:TotalCount><t:ChildFolderCount>0</t:ChildFolderCount>%s</t:ContactsFolder>`, xmlEscape(galFolderID(u)), galChangeKey(items), xmlEscape(parent), galDisplayName, len(items), galReadRights), nil
}

func (h *ewsHandler) findGALItems(ctx context.Context, u *storage.User, body string) (string, error) {
	items, err := h.galContacts(ctx, u)
	if err == storage.ErrUnauthorized {
		return ewsFault("ErrorAccessDenied", "Directory unavailable"), nil
	}
	if err != nil {
		return "", err
	}
	doc, err := parseProtocolXML([]byte(body))
	if err != nil {
		return "", err
	}
	if restriction := doc.find("Restriction"); restriction != nil {
		if len(restriction.Children) != 1 {
			return ewsFault("ErrorInvalidRestriction", "Invalid directory filter"), nil
		}
		if _, valid := galMatches(restriction.Children[0], galContact{AddressObject: &storage.AddressObject{}}); !valid {
			return ewsFault("ErrorInvalidRestriction", "Unsupported directory filter"), nil
		}
		filtered := make([]galContact, 0, len(items))
		for _, item := range items {
			match, valid := galMatches(restriction.Children[0], item)
			if !valid {
				return ewsFault("ErrorInvalidRestriction", "Unsupported directory filter"), nil
			}
			if match {
				filtered = append(filtered, item)
			}
		}
		items = filtered
	}
	total := len(items)
	page, ok := parseEWSIndexedItemPage(doc.find("IndexedPageItemView"), total)
	if !ok {
		return ewsFault("ErrorInvalidRequest", "Invalid directory page"), nil
	}
	plain := strings.EqualFold(strings.TrimSpace(doc.find("ItemShape").value("BodyType")), "Text")
	var b strings.Builder
	for _, item := range items[page.start:page.end] {
		b.WriteString(galContactXML(item, plain))
	}
	return fmt.Sprintf(`<m:FindItemResponse%s><m:ResponseMessages><m:FindItemResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:RootFolder %s><t:Items>%s</t:Items></m:RootFolder></m:FindItemResponseMessage></m:ResponseMessages></m:FindItemResponse>`, ewsNamespaces, page.attributes(total), b.String()), nil
}

func galMatches(n *protocolNode, item galContact) (bool, bool) {
	if n.Name.Local == "And" || n.Name.Local == "Or" {
		result := n.Name.Local == "And"
		for _, child := range n.Children {
			match, valid := galMatches(child, item)
			if !valid {
				return false, false
			}
			if n.Name.Local == "And" {
				result = result && match
			} else {
				result = result || match
			}
		}
		return result, len(n.Children) > 0
	}
	if n.Name.Local != "Contains" && n.Name.Local != "IsEqualTo" {
		return false, false
	}
	field, constant := n.find("FieldURI"), n.find("Constant")
	if field == nil || constant == nil {
		return false, false
	}
	var values []string
	switch nodeAttr(field, "FieldURI") {
	case "contacts:DisplayName", "contacts:FileAs", "item:Subject":
		values = []string{parseVCard(item.Data).FN}
	case "contacts:Department":
		values = []string{ewsContactValues(item.Data)["Department"]}
	case "contacts:EmailAddress", "contacts:EmailAddresses":
		values = []string{parseVCard(item.Data).Email}
	case "item:Categories":
		values = item.categories
	default:
		return false, false
	}
	query := nodeAttr(constant, "Value")
	comparison := nodeAttr(n, "ContainmentComparison")
	ignoreCase := comparison == "" || comparison == "IgnoreCase"
	if ignoreCase {
		query = strings.ToLower(query)
	} else if comparison != "Exact" {
		return false, false
	}
	mode := nodeAttr(n, "ContainmentMode")
	if n.Name.Local == "IsEqualTo" {
		mode = "FullString"
	}
	if mode != "" && mode != "Substring" && mode != "Prefixed" && mode != "FullString" {
		return false, false
	}
	for _, value := range values {
		if ignoreCase {
			value = strings.ToLower(value)
		}
		if (mode == "FullString" && value == query) || (mode == "Prefixed" && strings.HasPrefix(value, query)) ||
			((mode == "" || mode == "Substring") && strings.Contains(value, query)) {
			return true, true
		}
	}
	return false, true
}

func (h *ewsHandler) getGALItem(ctx context.Context, u *storage.User, id string, plain bool) (string, error) {
	if !strings.HasPrefix(id, galItemPrefix(u)) {
		return ewsFault("ErrorItemNotFound", "Directory entry unavailable"), nil
	}
	items, err := h.galContacts(ctx, u)
	if err == storage.ErrUnauthorized {
		return ewsFault("ErrorItemNotFound", "Directory entry unavailable"), nil
	}
	if err != nil {
		return "", err
	}
	for _, item := range items {
		if item.ID == id {
			return ewsNotificationSuccess("GetItem", "<m:Items>"+galContactXML(item, plain)+"</m:Items>"), nil
		}
	}
	return ewsFault("ErrorItemNotFound", "Directory entry unavailable"), nil
}

func (h *ewsHandler) readableEWSCollection(ctx context.Context, u *storage.User, id string) error {
	if id == galFolderID(u) {
		enabled, err := h.galEnabled(ctx, u)
		if err != nil {
			return err
		}
		if enabled {
			return nil
		}
		return storage.ErrUnauthorized
	}
	if h.mailboxRight(ctx, u.ID, id, "r") == nil {
		return nil
	}
	if _, err := h.ewsCalendar(ctx, u.ID, id, false); err == nil {
		return nil
	}
	_, err := (&easHandler{store: h.store}).resolveCollection(ctx, u.ID, id)
	return err
}
