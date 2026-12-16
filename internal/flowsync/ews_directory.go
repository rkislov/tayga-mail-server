// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/tayga/tms/internal/storage"
)

const ewsNamespaces = ` xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages" xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types"`

// Some EWS operations use ResponseMessageType directly, without ResponseMessages.
func ewsDirectResponse(op, code, message, payload string) string {
	class := "Success"
	if code != "NoError" {
		class = "Error"
	}
	if message != "" {
		message = "<m:MessageText>" + xmlEscape(message) + "</m:MessageText>"
	}
	return fmt.Sprintf(`<m:%sResponse%s ResponseClass="%s">%s<m:ResponseCode>%s</m:ResponseCode>%s</m:%sResponse>`, op, ewsNamespaces, class, message, code, payload, op)
}

type directoryEntry struct {
	name, email, kind, itemID string
	displayType               int
	userID, department        string
	galID                     string
	paths                     []string
}

func (e directoryEntry) mailbox() string {
	s := `<t:Name>` + xmlEscape(e.name) + `</t:Name><t:EmailAddress>` + xmlEscape(e.email) + `</t:EmailAddress><t:RoutingType>SMTP</t:RoutingType><t:MailboxType>` + e.kind + `</t:MailboxType>`
	if e.itemID != "" {
		s += `<t:ItemId Id="` + xmlEscape(e.itemID) + `"/>`
	}
	return s
}

func (e directoryEntry) departmentXML() string {
	if e.department == "" {
		return ""
	}
	return "<t:Department>" + xmlEscape(e.department) + "</t:Department>"
}

// ewsDirectoryEntries returns nil entries when the viewer has no GAL. An
// enabled directory can be empty, and is shared by directory search and
// persona lookups. Keep personal address books outside this projection.
func (h *ewsHandler) ewsDirectoryEntries(ctx context.Context, u *storage.User, includeChat bool) ([]directoryEntry, []*storage.CalendarResource, map[string]string, error) {
	enabled, err := h.galEnabled(ctx, u)
	if err != nil || !enabled || !u.Enabled {
		return nil, nil, nil, err
	}
	users, err := h.store.ListUsersByDomain(ctx, u.DomainID)
	if err != nil {
		return nil, nil, nil, err
	}
	// A streaming subscription may retain an older authenticated viewer.
	// Recheck the account in this same directory snapshot.
	if !slices.ContainsFunc(users, func(peer *storage.User) bool {
		return mapiVisibleDirectoryUser(u, peer) && peer.ID == u.ID && strings.EqualFold(peer.Email, u.Email)
	}) {
		return nil, nil, nil, nil
	}
	rooms, err := h.store.ListCalendarResourcesByDomain(ctx, u.DomainID, true)
	if err != nil {
		return nil, nil, nil, err
	}
	groups, err := h.store.ListDirectoryGroups(ctx, u.DomainID)
	if err != nil {
		return nil, nil, nil, err
	}
	var chatLinks map[string]string
	if includeChat {
		chatLinks = h.contactChatLinks(ctx, u, users)
	}
	paths := ewsOrgDepartmentPaths(u, users, groups)
	entries := make([]directoryEntry, 0, len(users)+len(groups))
	enabledResources := map[string]string{}
	for _, user := range users {
		if user.AuthSource == "resource" && user.Enabled && user.DomainID == u.DomainID && user.TenantID == u.TenantID {
			enabledResources[user.ID] = user.Email
		}
		if mapiVisibleDirectoryUser(u, user) {
			entries = append(entries, directoryEntry{
				name: user.DisplayLabel(), email: user.Email, kind: "Mailbox", userID: user.ID, galID: user.ID,
				paths: paths[user.ID], department: strings.Join(paths[user.ID], ", "),
			})
		}
	}
	visibleRooms := rooms[:0]
	for _, room := range rooms {
		if !room.Enabled || room.DomainID != u.DomainID || room.TenantID != u.TenantID ||
			room.Email == "" || enabledResources[room.UserID] != room.Email {
			continue
		}
		visibleRooms = append(visibleRooms, room)
		displayType := 0
		if room.Kind == "room" {
			displayType = 7
		} // PidTagDisplayTypeEx: DT_ROOM.
		if room.Kind == "equipment" {
			displayType = 8
		} // DT_EQUIPMENT.
		entries = append(entries, directoryEntry{name: room.DisplayName, email: room.Email, kind: "Mailbox", displayType: displayType, galID: room.UserID})
	}
	for _, group := range groups {
		if group.DomainID == u.DomainID {
			id := "group:" + group.ID
			entries = append(entries, directoryEntry{name: group.Name, email: group.Email, kind: "PublicDL", displayType: 1, galID: id, paths: paths[id]})
		}
	}
	return entries, visibleRooms, chatLinks, nil
}

func (h *ewsHandler) directoryEWS(ctx context.Context, u *storage.User, op, body string) (string, error) {
	root, err := parseProtocolXML([]byte(body))
	if err != nil {
		return "", err
	}
	req := root.find(op)
	if req == nil {
		return ewsFault("ErrorInvalidRequest", "Missing operation"), nil
	}
	full := op == "ResolveNames" && extractAttr(body, "ResolveNames", "ReturnFullContactData") == "true"
	entries, rooms, chatLinks, err := h.ewsDirectoryEntries(ctx, u, full)
	if err != nil {
		return "", err
	}
	enabled := entries != nil
	domain, err := h.store.GetDomainByID(ctx, u.DomainID)
	if err != nil {
		return "", err
	}
	// A stable synthetic list identifies this domain's rooms. It is not a mailbox.
	roomList := "tayga-rooms-" + domain.ID + "@" + domain.Name
	var b strings.Builder
	switch op {
	case "FindPeople":
		return h.findPeople(ctx, u, req, entries)
	case "GetRoomLists":
		for _, room := range rooms {
			if room.Kind == "room" {
				b.WriteString(`<t:Address>` + (directoryEntry{name: domain.Name, email: roomList, kind: "PublicDL"}).mailbox() + `</t:Address>`)
				break
			}
		}
		return ewsDirectResponse(op, "NoError", "", "<m:RoomLists>"+b.String()+"</m:RoomLists>"), nil
	case "GetRooms", "ExpandDL":
		requested := strings.TrimSpace(req.findValue("EmailAddress"))
		if op == "ExpandDL" && enabled {
			// Only groups in the caller's visible directory may be expanded.
			for _, entry := range entries {
				if entry.kind != "PublicDL" || !strings.EqualFold(entry.email, requested) {
					continue
				}
				members, e := h.store.ResolveRecipients(ctx, entry.email)
				if e != nil && !errors.Is(e, storage.ErrNoRecipients) {
					return "", e
				}
				for _, member := range members {
					b.WriteString("<t:Mailbox>" + (directoryEntry{name: member.DisplayName, email: member.Email, kind: "Mailbox"}).mailbox() + "</t:Mailbox>")
				}
				return ewsDLExpansion(b.String()), nil
			}
		}
		if !enabled || !strings.EqualFold(requested, roomList) {
			if op == "GetRooms" {
				return ewsDirectResponse(op, "ErrorNameResolutionNoResults", "Room list not found", ""), nil
			}
			return ewsOperationError(op, "ErrorNameResolutionNoResults", "Room list not found"), nil
		}
		for _, room := range rooms {
			if room.Kind != "room" {
				continue
			}
			entry := (directoryEntry{name: room.DisplayName, email: room.Email, kind: "Mailbox"}).mailbox()
			if op == "GetRooms" {
				b.WriteString("<t:Room><t:Id>" + entry + "</t:Id></t:Room>")
			} else {
				b.WriteString("<t:Mailbox>" + entry + "</t:Mailbox>")
			}
		}
		if op == "GetRooms" {
			return ewsDirectResponse(op, "NoError", "", "<m:Rooms>"+b.String()+"</m:Rooms>"), nil
		}
		return ewsDLExpansion(b.String()), nil
	}
	query := strings.ToLower(strings.TrimSpace(req.value("UnresolvedEntry")))
	query = strings.TrimPrefix(query, "smtp:")
	if query == "" || len(query) > 512 {
		return ewsOperationError(op, "ErrorInvalidRequest", "A non-empty search term is required"), nil
	}
	scope := extractAttr(body, "ResolveNames", "SearchScope")
	if scope == "" {
		scope = "ActiveDirectoryContacts"
	}
	switch scope {
	case "ActiveDirectory", "ActiveDirectoryContacts", "ContactsActiveDirectory", "Contacts":
	default:
		return ewsOperationError(op, "ErrorInvalidRequest", "Invalid search scope"), nil
	}
	directory := entries
	if scope == "Contacts" {
		entries = nil
	}
	if scope != "ActiveDirectory" {
		books := []string{}
		includeGAL := false
		if folders := req.child("ParentFolderIds"); folders != nil {
			for _, folder := range folders.Children {
				id, e := h.resolveEWSFolder(ctx, u, folder.render())
				if e != nil {
					return ewsOperationError(op, "ErrorAccessDenied", "Contact folder unavailable"), nil
				}
				if id == galFolderID(u) && enabled {
					includeGAL = true
					continue
				}
				book, e := h.store.GetAddressBookByID(ctx, u.ID, id)
				if e != nil || book.UserID != u.ID {
					return ewsOperationError(op, "ErrorAccessDenied", "Contact folder unavailable"), nil
				}
				books = append(books, id)
			}
		} else {
			book, e := h.store.GetAddressBookByName(ctx, u.ID, "default")
			if e != nil && e != storage.ErrNotFound {
				return "", e
			}
			if book != nil {
				books = append(books, book.ID)
			}
		}
		var contacts []directoryEntry
		if includeGAL {
			contacts = append(contacts, directory...)
		}
		for _, id := range books {
			cards, e := h.store.ListAddressObjects(ctx, id)
			if e != nil {
				return "", e
			}
			for _, card := range cards {
				c := parseVCard(card.Data)
				if c.Email != "" {
					contacts = append(contacts, directoryEntry{name: c.FN, email: c.Email, kind: "Contact", itemID: card.ID})
				}
			}
		}
		if scope == "ContactsActiveDirectory" {
			entries = append(contacts, entries...)
		} else {
			entries = append(entries, contacts...)
		}
	}
	seen := map[string]bool{}
	var matches []directoryEntry
	for _, entry := range entries {
		if !strings.Contains(strings.ToLower(entry.name+" "+entry.email), query) || seen[strings.ToLower(entry.email)] {
			continue
		}
		seen[strings.ToLower(entry.email)] = true
		if entry.name == "" {
			entry.name = entry.email
		}
		matches = append(matches, entry)
	}
	sort.SliceStable(matches, func(i, j int) bool {
		return strings.ToLower(matches[i].name+matches[i].email) < strings.ToLower(matches[j].name+matches[j].email)
	})
	if len(matches) == 0 {
		return ewsOperationError(op, "ErrorNameResolutionNoResults", "No results were found"), nil
	}
	last := len(matches) <= 100
	if !last {
		matches = matches[:100]
	}
	includePhotos := full && extractAttr(body, "ResolveNames", "ContactDataShape") == "AllProperties"
	for _, entry := range matches {
		b.WriteString("<t:Resolution><t:Mailbox>" + entry.mailbox() + "</t:Mailbox>")
		if full || entry.itemID != "" {
			source := "ActiveDirectory"
			if entry.itemID != "" {
				source = "Store"
			}
			b.WriteString("<t:Contact>")
			// ResolveNames has no ItemShape. Use the richest available body.
			b.WriteString(chatContactBodyXML(chatLinks[entry.userID], false))
			if entry.displayType != 0 {
				fmt.Fprintf(&b, `<t:ExtendedProperty><t:ExtendedFieldURI PropertyTag="0x3905" PropertyType="Integer"/><t:Value>%d</t:Value></t:ExtendedProperty>`, entry.displayType)
			}
			b.WriteString("<t:FileAs>" + xmlEscape(entry.name) + "</t:FileAs><t:DisplayName>" + xmlEscape(entry.name) + "</t:DisplayName><t:EmailAddresses><t:Entry Key=\"EmailAddress1\">SMTP:" + xmlEscape(entry.email) + "</t:Entry></t:EmailAddresses>" + chatHomePageXML(chatLinks[entry.userID]) + "<t:ContactSource>" + source + "</t:ContactSource>")
			b.WriteString(entry.departmentXML())
			if includePhotos && entry.userID != "" {
				if raw := exchangeThumbnail(ctx, h.store, entry.userID); raw != nil {
					b.WriteString("<t:Photo>" + base64.StdEncoding.EncodeToString(raw) + "</t:Photo>")
				}
			}
			b.WriteString("</t:Contact>")
		}
		b.WriteString("</t:Resolution>")
	}
	class, code := "Success", "NoError"
	if len(matches) > 1 {
		class, code = "Warning", "ErrorNameResolutionMultipleResults"
	}
	return fmt.Sprintf(`<m:ResolveNamesResponse%s><m:ResponseMessages><m:ResolveNamesResponseMessage ResponseClass="%s"><m:ResponseCode>%s</m:ResponseCode><m:ResolutionSet TotalItemsInView="%d" IncludesLastItemInRange="%t">%s</m:ResolutionSet></m:ResolveNamesResponseMessage></m:ResponseMessages></m:ResolveNamesResponse>`, ewsNamespaces, class, code, len(matches), last, b.String()), nil
}
func ewsDLExpansion(payload string) string {
	return `<m:ExpandDLResponse` + ewsNamespaces + `><m:ResponseMessages><m:ExpandDLResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:DLExpansion IncludesLastItemInRange="true">` + payload + `</m:DLExpansion></m:ExpandDLResponseMessage></m:ResponseMessages></m:ExpandDLResponse>`
}
func (n *protocolNode) findValue(name string) string {
	if child := n.find(name); child != nil {
		return child.Text
	}
	return ""
}
