// SPDX-License-Identifier: Apache-2.0
package flowsync

import "strings"

// On rejection report only the names of known schema elements and numeric
// property identifiers. Never copy text, arbitrary XML names, named property
// strings, GUIDs, user identifiers or contact details to the request log.
func contactRequestShape(root *protocolNode) []string {
	var fields []string
	var walk func(*protocolNode)
	walk = func(n *protocolNode) {
		if n == nil || len(fields) >= 48 {
			return
		}
		name := n.Name.Local
		switch name {
		case "Contact", "Updates", "SetItemField", "DeleteItemField", "ItemChanges", "ItemChange", "UpdateItem", "DeleteItem", "ItemId",
			"EmailAddresses", "PhoneNumbers", "EmailAddress", "PhoneNumber", "PhysicalAddresses", "ImAddresses", "CompleteName",
			"ItemClass", "Body", "MimeContent", "Sensitivity", "Importance", "ReminderIsSet", "ReminderMinutesBeforeStart", "ReminderDueBy",
			"Categories", "Children", "Companies", "Initials", "Generation", "Manager", "OfficeLocation", "Profession", "AssistantName", "ContactSource",
			"SpouseName", "Birthday", "WeddingAnniversary", "PostalAddressIndex", "BusinessHomePage", "Culture", "ExtendedProperty", "Value", "Values",
			"FieldURI", "HasPicture", "IsDistributionList", "IsRead", "IsDraft", "Flag", "DisplayNamePrefix", "CompanyMainPhone":
		case "IndexedFieldURI", "Entry":
			k := nodeAttr(n, "Key")
			if name == "IndexedFieldURI" {
				k = contactSelector(n)
			}
			if contactIndex("contacts:EmailAddress", k) || contactIndex("contacts:PhoneNumber", k) {
				name += ":" + k
			}
		case "ExtendedFieldURI":
			id, kind, err := attachedExtendedIdentity(n)
			if err != nil {
				name += ":invalid"
			} else if strings.Contains(id, ":name:") {
				name += ":named:" + kind
			} else {
				if _, suffix, hasID := strings.Cut(id, ":id:"); hasID {
					set := nodeAttr(n, "DistinguishedPropertySetId")
					if set == "" {
						set = "guid"
					}
					id = set + ":" + suffix
				}
				name += ":" + id + ":" + kind
			}
		default:
			if !contactScalar(name) {
				name = "unknown"
			}
		}
		if len(n.Attr) > 0 && n.Name.Local != "ExtendedFieldURI" {
			name += "@"
		}
		if len(n.Children) == 0 && strings.TrimSpace(n.Text) == "" {
			name += "/"
		}
		fields = append(fields, name)
		for _, child := range n.Children {
			if len(fields) >= 48 {
				break
			}
			walk(child)
		}
	}
	walk(root)
	return fields
}
