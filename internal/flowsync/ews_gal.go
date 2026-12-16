// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/tayga/tms/internal/storage"
)

// A virtual, read-only address book makes the directory browsable in clients
// which only show mailbox folders in People. No copies enter personal contacts.
func galFolderID(u *storage.User) string   { return "ews-gal:" + u.ID + ":" + u.DomainID }
func galItemPrefix(u *storage.User) string { return "ews-gal-item:" + u.ID + ":" }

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
	chatURL string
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
	enabled, err := h.galEnabled(ctx, u)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, storage.ErrUnauthorized
	}
	users, err := h.store.ListUsersByDomain(ctx, u.DomainID)
	if err != nil {
		return nil, err
	}
	rooms, err := h.store.ListCalendarResourcesByDomain(ctx, u.DomainID, true)
	if err != nil {
		return nil, err
	}
	resources := map[string]string{}
	for _, room := range rooms {
		resources[room.Email] = room.DisplayName
	}
	sort.Slice(users, func(i, j int) bool {
		return strings.ToLower(users[i].DisplayName+users[i].Email) < strings.ToLower(users[j].DisplayName+users[j].Email)
	})
	chatLinks := h.contactChatLinks(ctx, u, users)
	var out []galContact
	for _, peer := range users {
		if !peer.Enabled || peer.TenantID != u.TenantID {
			continue
		}
		name := peer.DisplayName
		if peer.AuthSource == "resource" {
			var ok bool
			name, ok = resources[peer.Email]
			if !ok {
				continue
			}
		}
		if name == "" {
			name = peer.Email
		}
		data := buildVCARD(peer.ID, map[string]string{"FileAs": name, "Email1Address": peer.Email})
		link := chatLinks[peer.ID]
		version := data
		if link != "" {
			// Refresh cached cards whose notes only contained the plain URL.
			version += "\x00chat-v3\x00" + link
		}
		card := &storage.AddressObject{ID: galItemPrefix(u) + peer.ID, AddressBookID: galFolderID(u), UID: peer.ID, Data: data, ETag: digest(version)}
		out = append(out, galContact{AddressObject: card, chatURL: link})
	}
	return out, nil
}

func galContactXML(o galContact, plain bool) string {
	v := ewsContactValues(o.Data)
	v["BusinessHomePage"] = o.chatURL
	return renderEWSContact(o.AddressObject, v, chatContactBodyXML(o.chatURL, plain), true)
}

func (h *ewsHandler) galFolderXML(ctx context.Context, u *storage.User) (string, error) {
	enabled, err := h.galEnabled(ctx, u)
	if err != nil || !enabled {
		return "", err
	}
	items, err := h.galContacts(ctx, u)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`<t:ContactsFolder><t:FolderId Id="%s" ChangeKey="%s"/><t:ParentFolderId Id="%s"/><t:FolderClass>IPF.Contact</t:FolderClass><t:DisplayName>Общий адресный список (GAL)</t:DisplayName><t:TotalCount>%d</t:TotalCount><t:ChildFolderCount>0</t:ChildFolderCount>%s</t:ContactsFolder>`, xmlEscape(galFolderID(u)), galChangeKey(items), xmlEscape("root:"+u.ID), len(items), galReadRights), nil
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
		if _, valid := galMatches(restriction.Children[0], &storage.AddressObject{}); !valid {
			return ewsFault("ErrorInvalidRestriction", "Unsupported directory filter"), nil
		}
		filtered := make([]galContact, 0, len(items))
		for _, item := range items {
			match, valid := galMatches(restriction.Children[0], item.AddressObject)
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

func galMatches(n *protocolNode, item *storage.AddressObject) (bool, bool) {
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
	c := parseVCard(item.Data)
	value := ""
	switch nodeAttr(field, "FieldURI") {
	case "contacts:DisplayName", "contacts:FileAs", "item:Subject":
		value = c.FN
	case "contacts:EmailAddress", "contacts:EmailAddresses":
		value = c.Email
	default:
		return false, false
	}
	query := nodeAttr(constant, "Value")
	comparison := nodeAttr(n, "ContainmentComparison")
	if comparison == "" || comparison == "IgnoreCase" {
		value, query = strings.ToLower(value), strings.ToLower(query)
	} else if comparison != "Exact" {
		return false, false
	}
	if n.Name.Local == "IsEqualTo" {
		return value == query, true
	}
	switch nodeAttr(n, "ContainmentMode") {
	case "", "Substring":
		return strings.Contains(value, query), true
	case "Prefixed":
		return strings.HasPrefix(value, query), true
	case "FullString":
		return value == query, true
	default:
		return false, false
	}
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
