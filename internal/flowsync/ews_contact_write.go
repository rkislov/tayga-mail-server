// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/tayga/tms/internal/mailsearch"
	"github.com/tayga/tms/internal/storage"
)

func (h *ewsHandler) batchCreateContacts(ctx context.Context, u *storage.User, doc, items *protocolNode) (string, error) {
	if len(items.Children) > 512 {
		return ewsOperationError("CreateItem", "ErrorBatchProcessingStopped", "Too many contacts"), nil
	}
	for _, item := range items.Children {
		if item.Name.Local != "Contact" {
			return ewsOperationError("CreateItem", "ErrorInvalidRequest", "Mixed contact batch"), nil
		}
	}
	var out strings.Builder
	children := items.Children
	for _, item := range children {
		items.Children = []*protocolNode{item}
		xml, err := h.createItem(ctx, u, doc.render())
		if err != nil {
			out.WriteString(folderWriteMessage("CreateItem", "ErrorInternalServerError", "Cannot create contact", ""))
			continue
		}
		reply, err := parseProtocolXML([]byte(xml))
		if err != nil {
			return "", err
		}
		if result := reply.find("CreateItemResponseMessage"); result != nil {
			out.WriteString(result.render())
		} else {
			out.WriteString(folderWriteMessage("CreateItem", reply.findValue("ResponseCode"), reply.findValue("MessageText"), ""))
		}
	}
	return "<m:CreateItemResponse" + ewsNamespaces + "><m:ResponseMessages>" + out.String() + "</m:ResponseMessages></m:CreateItemResponse>", nil
}

func (h *ewsHandler) writeEWSContact(ctx context.Context, u *storage.User, o *storage.AddressObject, node *protocolNode, op string) (string, error) {
	if t := traceRequestFromContext(ctx); t != nil {
		t.EWSContactWrites++
	}
	create, remove := op == "CreateItem", op == "DeleteItem"
	invalid := func() (string, error) {
		if t := traceRequestFromContext(ctx); t != nil && len(t.EWSRejectedContactFields) == 0 {
			t.EWSRejectedContactFields = contactRequestShape(node)
		}
		return ewsOperationError(op, "ErrorInvalidPropertySet", "Invalid or unsupported contact edit"), nil
	}
	conflict := func() (string, error) {
		return ewsOperationError(op, "ErrorIrresolvableConflict", "Contact changed"), nil
	}
	if node == nil {
		return invalid()
	}
	if !create {
		id := node.find("ItemId")
		if nodeAttr(id, "Id") != o.ID || !contactAttrs(id, "Id", "ChangeKey") {
			return invalid()
		}
		if key := nodeAttr(id, "ChangeKey"); key != "" && !validEWSContactKey(o, key) {
			return conflict()
		}
	}
	edit := *o
	if !remove {
		edits := contactEdits{fields: make(map[string]string), properties: make(contactProperties)}
		if create {
			if !edits.addFields(node, "", true) {
				return invalid()
			}
			edit.Data = buildVCARD(edit.UID, nil)
		} else if !edits.parseUpdates(node) {
			return invalid()
		}
		if len(edits.fields) == 0 && len(edits.properties) == 0 {
			return invalid()
		}
		data, ok := applyEWSContactEdits(edit.Data, edits)
		if !ok {
			return invalid()
		}
		if len(data) > 2<<20 && len(data) > len(edit.Data) {
			return ewsOperationError(op, "ErrorDataSizeLimitExceeded", "Contact too large"), nil
		}
		edit.Data = data
	}
	writer, ok := h.store.(interface {
		SaveEWSContact(context.Context, string, *storage.AddressObject, string, bool, bool) (*storage.AddressObject, error)
	})
	if !ok {
		return ewsOperationError(op, "ErrorInvalidRequest", "Contact writes unavailable"), nil
	}
	saved, err := writer.SaveEWSContact(ctx, u.ID, &edit, o.ETag, create, remove)
	switch {
	case errors.Is(err, storage.ErrCalendarConflict):
		return conflict()
	case errors.Is(err, storage.ErrUnauthorized):
		return ewsOperationError(op, "ErrorAccessDenied", "Contact write denied"), nil
	case err != nil:
		return "", err
	case remove:
		return ewsDeleteResponse(), nil
	}
	return ewsNotificationSuccess(op, fmt.Sprintf(`<m:Items><t:Contact><t:ItemId Id="%s" ChangeKey="%s"/></t:Contact></m:Items>`, xmlEscape(saved.ID), xmlEscape(ewsContactChangeKey(saved)))), nil
}

func contactAttrs(n *protocolNode, allowed ...string) bool {
	seen := map[string]bool{}
	for _, a := range n.Attr {
		if a.Name.Space != "" || !slices.Contains(allowed, a.Name.Local) || seen[a.Name.Local] {
			return false
		}
		seen[a.Name.Local] = true
	}
	return true
}

func contactScalar(name string) bool {
	switch name {
	case "Body", "Subject", "FileAs", "FileAsMapping", "DisplayName", "GivenName", "MiddleName", "Surname", "Nickname", "CompanyName", "Department", "JobTitle", "BusinessHomePage":
		return true
	}
	return false
}

func contactIndex(uri, key string) bool {
	return uri == "contacts:EmailAddress" && slices.Contains(contactEmailKeys, key) ||
		uri == "contacts:PhoneNumber" && contactPhoneHeads[key] != ""
}

// Reject unknown selectors and paths that disagree with the payload. A
// SetItemField without a selector is retained for earlier FlowSync clients.
func contactSelector(path *protocolNode) string {
	if len(path.Children) != 0 || strings.TrimSpace(path.Text) != "" {
		return ""
	}
	uri := nodeAttr(path, "FieldURI")
	switch path.Name.Local {
	case "IndexedFieldURI":
		if key := nodeAttr(path, "FieldIndex"); contactAttrs(path, "FieldURI", "FieldIndex") && contactIndex(uri, key) {
			return key
		}
	case "FieldURI":
		if !contactAttrs(path, "FieldURI") {
			return ""
		}
		switch uri {
		case "item:Body", "item:Subject":
			return strings.TrimPrefix(uri, "item:")
		case "contacts:EmailAddress":
			return "EmailAddress1"
		case "contacts:PhoneNumber":
			return "MobilePhone"
		}
		if key, ok := strings.CutPrefix(uri, "contacts:"); ok && key != "Body" && key != "Subject" && contactScalar(key) {
			return key
		}
	}
	return ""
}

type contactEdits struct {
	fields     map[string]string
	properties contactProperties
}

func (e contactEdits) parseUpdates(node *protocolNode) bool {
	edits := e.fields
	if changes := node.child("ItemChanges"); changes != nil {
		if len(changes.Children) != 1 || changes.child("ItemChange") == nil {
			return false
		}
		node = changes.child("ItemChange")
	}
	if len(node.Children) != 2 || node.child("ItemId") == nil {
		return false
	}
	updates := node.child("Updates")
	if updates == nil {
		return e.addFields(node.child("Contact"), "", false)
	}
	// Outlook for Mac can replace an indexed value in two steps. Only an
	// explicit indexed delete with an empty matching entry may be followed
	// by one set of that same index. Reject all other duplicate edits.
	cleared := make(map[string]bool)
	for _, change := range updates.Children {
		if len(change.Children) == 0 {
			return false
		}
		if path := change.Children[0]; path.Name.Local == "ExtendedFieldURI" {
			switch change.Name.Local {
			case "DeleteItemField":
				if len(change.Children) != 1 || !e.properties.record(path, nil) {
					return false
				}
			case "SetItemField":
				item := change.child("Contact")
				if len(change.Children) != 2 || !validContactItem(item) || len(item.Children) != 1 || !e.properties.record(path, item.Children[0]) {
					return false
				}
			default:
				return false
			}
			continue
		}
		switch change.Name.Local {
		case "DeleteItemField":
			key := contactSelector(change.Children[0])
			if _, dup := edits[key]; dup || key == "" {
				return false
			}
			if len(change.Children) == 1 {
				edits[key] = ""
				continue
			}
			if len(change.Children) != 2 || change.Children[0].Name.Local != "IndexedFieldURI" {
				return false
			}
			item := change.Children[1]
			if !validContactItem(item) || len(item.Children) != 1 || strings.TrimSpace(item.Text) != "" {
				return false
			}
			list := item.Children[0]
			if (list.Name.Local != "EmailAddresses" && list.Name.Local != "PhoneNumbers") || strings.TrimSpace(list.Text) != "" || !e.addFields(item, key, false) || edits[key] != "" {
				return false
			}
			cleared[key] = true
		case "SetItemField":
			path := ""
			if len(change.Children) == 2 {
				path = contactSelector(change.Children[0])
				if path == "" {
					return false
				}
			} else if len(change.Children) != 1 {
				return false
			}
			if cleared[path] && change.Children[0].Name.Local == "IndexedFieldURI" {
				delete(edits, path)
				delete(cleared, path)
			}
			if !e.addFields(change.Children[len(change.Children)-1], path, false) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func validContactItem(item *protocolNode) bool {
	if item == nil || item.Name.Local != "Contact" || len(item.Children) == 0 {
		return false
	}
	// XML serializers may redundantly specify the declared schema type.
	if len(item.Attr) != 0 {
		a := item.Attr[0]
		_, local, qualified := strings.Cut(a.Value, ":")
		if !qualified {
			local = a.Value
		}
		if len(item.Attr) != 1 || a.Name.Space != "http://www.w3.org/2001/XMLSchema-instance" || a.Name.Local != "type" || local != "ContactItemType" {
			return false
		}
	}
	return true
}

func (e contactEdits) addFields(item *protocolNode, path string, create bool) bool {
	if !validContactItem(item) || path != "" && len(item.Children) != 1 {
		return false
	}
	edits := e.fields
	set := func(key, value string) bool {
		if _, dup := edits[key]; dup || path != "" && path != key {
			return false
		}
		if key != "Body" {
			if strings.ContainsAny(value, "\r\n\x00") {
				return false
			}
			value = strings.TrimSpace(value)
		}
		if value != "" && slices.Contains(contactEmailKeys, key) {
			if _, err := calendarEmail(value); err != nil {
				return false
			}
		}
		edits[key] = value
		return true
	}
	seen := map[string]bool{}
	for _, field := range item.Children {
		key := field.Name.Local
		if key == "ExtendedProperty" && create {
			if !e.properties.record(field.child("ExtendedFieldURI"), field) {
				return false
			}
			continue
		}
		if seen[key] {
			return false
		}
		seen[key] = true
		// Outlook sends item defaults and unused collections even for a
		// new name-only contact. Never treat these as edits of an existing card.
		if create && len(field.Children) == 0 && len(field.Attr) == 0 {
			switch key {
			case "EmailAddresses", "PhoneNumbers", "ImAddresses", "PhysicalAddresses", "Categories", "Children", "Companies":
				if strings.TrimSpace(field.Text) == "" {
					continue
				}
			case "Importance", "Sensitivity":
				if field.Text == "Normal" {
					continue
				}
			case "ReminderIsSet":
				if field.Text == "false" || field.Text == "0" {
					continue
				}
			case "PostalAddressIndex":
				if field.Text == "None" {
					continue
				}
			}
		}
		if key == "EmailAddresses" || key == "PhoneNumbers" {
			if len(field.Attr) != 0 || len(field.Children) == 0 || path != "" && len(field.Children) != 1 {
				return false
			}
			uri, legacy := "contacts:EmailAddress", "EmailAddress1"
			if key == "PhoneNumbers" {
				uri, legacy = "contacts:PhoneNumber", "MobilePhone"
			}
			for _, entry := range field.Children {
				if entry.Name.Local != "Entry" || len(entry.Children) != 0 {
					return false
				}
				k := nodeAttr(entry, "Key")
				if len(entry.Attr) == 0 && len(field.Children) == 1 && path == "" {
					k = legacy
				}
				if key == "EmailAddresses" {
					if !contactAttrs(entry, "Key", "Name", "RoutingType", "MailboxType") {
						return false
					}
					if routing := nodeAttr(entry, "RoutingType"); routing != "" && !strings.EqualFold(routing, "SMTP") {
						return false
					}
				} else if !contactAttrs(entry, "Key") {
					return false
				}
				if !contactIndex(uri, k) || !set(k, entry.Text) {
					return false
				}
			}
			continue
		}
		if len(field.Children) != 0 || key != "Body" && len(field.Attr) != 0 {
			return false
		}
		value := field.Text
		switch key {
		case "ItemClass":
			if !create || value != "IPM.Contact" {
				return false
			}
			continue
		case "EmailAddress":
			key = "EmailAddress1"
		case "PhoneNumber":
			key = "MobilePhone"
		case "Body":
			if !contactAttrs(field, "BodyType") {
				return false
			}
			switch nodeAttr(field, "BodyType") {
			case "", "Text":
			case "HTML":
				value = strings.TrimSpace(mailsearch.ExtractHTMLText(value))
			default:
				return false
			}
			value = easCalendarLineEndings.Replace(value)
		case "FileAsMapping":
			if !contactFileAsMapping(value) {
				return false
			}
		case "BusinessHomePage":
			if value != "" && !contactWebURL(value) {
				return false
			}
		default:
			if !contactScalar(key) {
				return false
			}
		}
		if !set(key, value) {
			return false
		}
	}
	return true
}
