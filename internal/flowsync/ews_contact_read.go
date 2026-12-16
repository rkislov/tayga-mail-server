// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"fmt"
	"strings"

	"github.com/tayga/tms/internal/storage"
)

// Folder permissions describe operations on the folder itself. The owner
// can create contacts but cannot rename or delete a book through EWS.
const personalBookRights = `<t:EffectiveRights><t:CreateAssociated>false</t:CreateAssociated><t:CreateContents>true</t:CreateContents><t:CreateHierarchy>false</t:CreateHierarchy><t:Delete>false</t:Delete><t:Modify>false</t:Modify><t:Read>true</t:Read></t:EffectiveRights>`
const personalContactRights = `<t:EffectiveRights><t:CreateAssociated>false</t:CreateAssociated><t:CreateContents>false</t:CreateContents><t:CreateHierarchy>false</t:CreateHierarchy><t:Delete>true</t:Delete><t:Modify>true</t:Modify><t:Read>true</t:Read></t:EffectiveRights>`

func ewsPersonalBookXML(ab *storage.AddressBook, display string, count, children int) string {
	alias := ""
	if ab.Name == "default" {
		alias = "<t:DistinguishedFolderId>contacts</t:DistinguishedFolderId>"
	}
	return fmt.Sprintf(`<t:ContactsFolder><t:FolderId Id="%s" ChangeKey="contact-v3-%d"/><t:ParentFolderId Id="%s"/><t:FolderClass>IPF.Contact</t:FolderClass><t:DisplayName>%s</t:DisplayName><t:TotalCount>%d</t:TotalCount><t:ChildFolderCount>%d</t:ChildFolderCount>%s%s</t:ContactsFolder>`,
		xmlEscape(ab.ID), children, xmlEscape("root:"+ab.UserID), xmlEscape(display), count, children, personalBookRights, alias)
}

func ewsContactChangeKey(o *storage.AddressObject) string {
	return digest("contact-v3:" + o.ETag)
}

func validEWSContactKey(o *storage.AddressObject, key string) bool {
	// Accept offline edits made before the projection changed, but only
	// while the vCard is still exactly the revision the client saw.
	return key == ewsContactChangeKey(o) || key == digest("contact-v2:"+o.ETag)
}

func ewsContactXML(o *storage.AddressObject) string {
	v := ewsContactValues(o.Data)
	body := ""
	if note := v["Body"]; note != "" {
		body = `<t:Body BodyType="Text">` + xmlEscape(note) + "</t:Body>"
	}
	return renderEWSContact(o, v, body, false)
}

// Keep base and contact properties in ContactItemType schema order. The
// caller establishes provenance; a personal card matching a directory email
// remains a separate editable item even when both share a display name.
func renderEWSContact(o *storage.AddressObject, v map[string]string, bodyXML string, directory bool, categories ...string) string {
	rights, source := personalContactRights, "Store"
	if directory {
		rights, source = galReadRights, "ActiveDirectory"
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<t:Contact><t:ItemId Id="%s" ChangeKey="%s"/><t:ParentFolderId Id="%s"/><t:ItemClass>IPM.Contact</t:ItemClass><t:Subject>%s</t:Subject>%s`,
		xmlEscape(o.ID), ewsContactChangeKey(o), xmlEscape(o.AddressBookID), xmlEscape(v["Subject"]), bodyXML)
	if len(categories) > 0 {
		b.WriteString("<t:Categories>")
		for _, category := range categories {
			fmt.Fprintf(&b, "<t:String>%s</t:String>", xmlEscape(category))
		}
		b.WriteString("</t:Categories>")
	}
	if !directory && v["ContactMetadata"] != "" {
		if props, ok := readContactProperties(v["ContactMetadata"]); ok {
			b.WriteString(props.render())
		}
	}
	b.WriteString(rights)
	field := func(key string) {
		if value := v[key]; value != "" {
			fmt.Fprintf(&b, "<t:%s>%s</t:%s>", key, xmlEscape(value), key)
		}
	}
	for _, k := range []string{"FileAs", "FileAsMapping", "DisplayName", "GivenName", "MiddleName", "Nickname"} {
		field(k)
	}
	fmt.Fprintf(&b, `<t:CompleteName><t:FirstName>%s</t:FirstName><t:MiddleName>%s</t:MiddleName><t:LastName>%s</t:LastName><t:FullName>%s</t:FullName></t:CompleteName>`, xmlEscape(v["GivenName"]), xmlEscape(v["MiddleName"]), xmlEscape(v["Surname"]), xmlEscape(v["DisplayName"]))
	field("CompanyName")
	dictionary := func(name string, keys ...string) {
		open := false
		for _, k := range keys {
			if v[k] == "" {
				continue
			}
			if !open {
				fmt.Fprintf(&b, "<t:%s>", name)
				open = true
			}
			fmt.Fprintf(&b, `<t:Entry Key="%s">%s</t:Entry>`, k, xmlEscape(v[k]))
		}
		if open {
			fmt.Fprintf(&b, "</t:%s>", name)
		}
	}
	dictionary("EmailAddresses", "EmailAddress1", "EmailAddress2", "EmailAddress3")
	dictionary("PhoneNumbers", "MobilePhone", "BusinessPhone", "HomePhone")
	field("BusinessHomePage")
	b.WriteString("<t:ContactSource>" + source + "</t:ContactSource>")
	field("Department")
	field("JobTitle")
	field("Surname")
	b.WriteString("</t:Contact>")
	return b.String()
}
