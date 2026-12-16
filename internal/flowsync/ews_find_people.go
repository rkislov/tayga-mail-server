// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/tayga/tms/internal/storage"
)

func (h *ewsHandler) findPeople(ctx context.Context, user *storage.User, request *protocolNode, directory []directoryEntry) (string, error) {
	const op = "FindPeople"
	failure := func(code, text string) (string, error) { return ewsDirectResponse(op, code, text, ""), nil }
	query := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(request.value("QueryString"))), "smtp:")
	if len(query) > 512 {
		return failure("ErrorInvalidRequest", "Search term is too long")
	}
	if request.child("Restriction") != nil || request.child("AggregationRestriction") != nil {
		return failure("ErrorInvalidRestriction", "People search restrictions are unavailable")
	}

	var book *storage.AddressBook
	var err error
	entries := directory
	if parent := request.child("ParentFolderId"); parent == nil {
		book, err = h.store.GetAddressBookByName(ctx, user.ID, "default")
		if errors.Is(err, storage.ErrNotFound) {
			err = nil
		}
	} else {
		if len(parent.Children) != 1 {
			return failure("ErrorInvalidRequest", "A single people folder is required")
		}
		folder := parent.Children[0]
		id := nodeAttr(folder, "Id")
		if mailbox := folder.child("Mailbox"); mailbox != nil && !strings.EqualFold(mailbox.value("EmailAddress"), user.Email) {
			return failure("ErrorAccessDenied", "People folder unavailable")
		}
		switch {
		case folder.Name.Local == "DistinguishedFolderId" && strings.EqualFold(id, "directory"):
			if query == "" {
				return failure("ErrorInvalidRequest", "Directory search requires a query")
			}
		case folder.Name.Local == "FolderId" && id == galFolderID(user):
			// The viewer's virtual ContactsFolder supports browsing as well as
			// searching. Never fall back to personal contacts when GAL is off.
			if directory == nil {
				return failure("ErrorAccessDenied", "People folder unavailable")
			}
		case folder.Name.Local == "DistinguishedFolderId" && strings.EqualFold(id, "contacts"):
			entries = nil
			book, err = h.store.GetAddressBookByName(ctx, user.ID, "default")
		case folder.Name.Local == "FolderId" && id != "":
			entries = nil
			book, err = h.store.GetAddressBookByID(ctx, user.ID, id)
			if err == nil && book.UserID != user.ID {
				return failure("ErrorAccessDenied", "People folder unavailable")
			}
		default:
			return failure("ErrorFolderNotFound", "People folder unavailable")
		}
	}
	if errors.Is(err, storage.ErrNotFound) || errors.Is(err, storage.ErrUnauthorized) {
		return failure("ErrorFolderNotFound", "People folder unavailable")
	}
	if err != nil {
		return "", err
	}
	if book != nil {
		cards, err := h.store.ListAddressObjects(ctx, book.ID)
		if err != nil {
			return "", err
		}
		for _, card := range cards {
			contact := parseVCard(card.Data)
			if contact.Email != "" {
				entries = append(entries, directoryEntry{name: contact.FN, email: contact.Email, kind: "Contact", itemID: card.ID})
			}
		}
	}

	var matches []directoryEntry
	seen := make(map[string]bool)
	for _, entry := range entries {
		address := strings.ToLower(entry.email)
		if address == "" || seen[address] || !strings.Contains(strings.ToLower(entry.name+" "+entry.email), query) {
			continue
		}
		seen[address] = true
		if entry.name == "" {
			entry.name = entry.email
		}
		matches = append(matches, entry)
	}
	descending := false
	emailOrder := false
	if order := request.child("SortOrder"); order != nil && len(order.Children) != 0 {
		if len(order.Children) != 1 {
			return failure("ErrorUnsupportedPathForSortGroup", "Unsupported people sorting")
		}
		field := order.Children[0]
		switch nodeAttr(field.child("FieldURI"), "FieldURI") {
		case "persona:DisplayName", "persona:FileAs":
		case "persona:EmailAddress":
			emailOrder = true
		default:
			return failure("ErrorUnsupportedPathForSortGroup", "Unsupported people sorting")
		}
		descending = nodeAttr(field, "Order") == "Descending"
	}
	slices.SortStableFunc(matches, func(a, b directoryEntry) int {
		cmp := 0
		if !emailOrder {
			cmp = strings.Compare(strings.ToLower(a.name), strings.ToLower(b.name))
		}
		if cmp == 0 {
			cmp = strings.Compare(strings.ToLower(a.email), strings.ToLower(b.email))
		}
		if descending {
			return -cmp
		}
		return cmp
	})
	view := request.child("IndexedPageItemView")
	page, ok := parseEWSPeoplePage(view, len(matches))
	if !ok {
		if trace := traceRequestFromContext(ctx); trace != nil {
			base := nodeAttr(view, "BasePoint")
			if base != "Beginning" && base != "End" && base != "" {
				base = "invalid"
			}
			offset, offsetErr := strconv.Atoi(nodeAttr(view, "Offset"))
			limit, limitErr := strconv.Atoi(nodeAttr(view, "MaxEntriesReturned"))
			trace.EWSPeopleInvalidPage = fmt.Sprintf("base=%q offset=%d offset_valid=%t limit=%d limit_valid=%t", base, offset, offsetErr == nil, limit, limitErr == nil)
		}
		return failure("ErrorInvalidRequest", "Invalid people page")
	}
	end := min(page.end, page.start+100)
	var out strings.Builder
	out.WriteString("<m:People>")
	for _, entry := range matches[page.start:end] {
		out.WriteString("<t:Persona>" + ewsPersonaContents(user, entry) + "</t:Persona>")
	}
	fmt.Fprintf(&out, `</m:People><m:TotalNumberOfPeopleInView>%d</m:TotalNumberOfPeopleInView><m:FirstMatchingRowIndex>%d</m:FirstMatchingRowIndex><m:FirstLoadedRowIndex>%d</m:FirstLoadedRowIndex>`, len(matches), page.start, page.start)
	if trace := traceRequestFromContext(ctx); trace != nil {
		trace.ItemCount = end - page.start
	}
	return ewsDirectResponse(op, "NoError", "", out.String()), nil
}

func ewsPersonaID(user *storage.User, entry directoryEntry) string {
	return base64.StdEncoding.EncodeToString([]byte("tayga-persona:" + digest(user.ID+"\x00"+strings.ToLower(entry.email))))
}

func ewsPersonaContents(user *storage.User, entry directoryEntry) string {
	typeName := "Person"
	if entry.kind == "PublicDL" {
		typeName = "DistributionList"
	}
	address := entry.mailbox()
	return fmt.Sprintf(`<t:PersonaId Id="%s"/><t:PersonaType>%s</t:PersonaType><t:DisplayName>%s</t:DisplayName>%s<t:EmailAddress>%s</t:EmailAddress><t:EmailAddresses><t:EmailAddress>%s</t:EmailAddress></t:EmailAddresses>`,
		ewsPersonaID(user, entry), typeName, xmlEscape(entry.name), entry.departmentXML(), address, address)
}

func parseEWSPeoplePage(view *protocolNode, total int) (ewsIndexedItemPage, bool) {
	if view == nil {
		return parseEWSIndexedItemPage(nil, total)
	}
	// Outlook can omit paging attributes when it requests the first page of
	// autocomplete results. Keep FindItem's stricter parser for other views.
	page := *view
	page.Attr = slices.DeleteFunc(slices.Clone(view.Attr), func(attr xml.Attr) bool { return attr.Value == "" })
	for _, field := range []struct{ name, fallback string }{
		{"Offset", "0"}, {"BasePoint", "Beginning"}, {"MaxEntriesReturned", "100"},
	} {
		if nodeAttr(view, field.name) == "" {
			page.Attr = append(page.Attr, xml.Attr{Name: xml.Name{Local: field.name}, Value: field.fallback})
		}
	}
	return parseEWSIndexedItemPage(&page, total)
}
