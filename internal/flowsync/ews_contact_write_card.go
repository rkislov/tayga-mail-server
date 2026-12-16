// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"cmp"
	"net/url"
	"strings"
)

// Index the first editable instance of each EWS field, retaining the original
// content lines. Re-encoding a whole card would discard opaque properties,
// group labels, folded photos and parameters not understood by Outlook.
type ewsCardField struct {
	line      int
	head, raw string
}

type ewsContactCard struct {
	lines  []string
	fields map[string]ewsCardField
}

var contactCardNames = map[string]string{
	contactMetadataHead: "ContactMetadata",
	"FN":                "DisplayName", "N": "Name", "NICKNAME": "Nickname", "ORG": "CompanyName",
	"TITLE": "JobTitle", "X-DEPARTMENT": "Department", "NOTE": "Body", "URL": "BusinessHomePage",
	"X-FILE-AS": "FileAs", "X-TAYGA-FILE-AS-MAPPING": "FileAsMapping", "X-TAYGA-SUBJECT": "Subject",
}

var contactEmailKeys = []string{"EmailAddress1", "EmailAddress2", "EmailAddress3"}

func contactFileAsMapping(s string) bool {
	switch s {
	case "None", "LastCommaFirst", "FirstSpaceLast", "Company", "LastCommaFirstCompany",
		"CompanyLastFirst", "LastFirst", "LastFirstCompany", "CompanyLastCommaFirst",
		"LastFirstSuffix", "LastSpaceFirstCompany", "CompanyLastSpaceFirst", "LastSpaceFirst",
		"DisplayName", "FirstName", "LastFirstMiddleSuffix", "LastName", "Empty":
		return true
	}
	return false
}

func contactWebURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" &&
		u.User == nil && !strings.ContainsAny(s, " \t\r\n\\")
}

// A colon in a quoted parameter is not the start of the field value. Semicolons
// in structured values can be escaped, including after an escaped backslash.
func contactCut(s string, sep byte, params bool) (string, string, bool) {
	quoted := false
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\':
			i++
		case params && s[i] == '"':
			quoted = !quoted
		case !quoted && s[i] == sep:
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

func contactComponents(raw string, minFields int) []string {
	var parts []string
	for {
		value, rest, more := contactCut(raw, ';', false)
		parts = append(parts, value)
		if !more {
			break
		}
		raw = rest
	}
	for len(parts) < minFields {
		parts = append(parts, "")
	}
	return parts
}

func contactPhoneKey(params string) string {
	types := map[string]bool{}
	for params != "" {
		field, rest, _ := contactCut(params, ';', true)
		params = rest
		key, value, ok := strings.Cut(strings.ToUpper(field), "=")
		if !ok {
			value = key
		} else if key != "TYPE" {
			continue
		}
		for t := range strings.SplitSeq(strings.Trim(value, "\""), ",") {
			types[strings.TrimSpace(t)] = true
		}
	}
	switch {
	case types["FAX"] || types["PAGER"]:
		return ""
	case types["CELL"] || types["MOBILE"]:
		return "MobilePhone"
	case types["WORK"]:
		return "BusinessPhone"
	case types["HOME"]:
		return "HomePhone"
	default:
		return "OtherPhone"
	}
}

var contactUnfold = strings.NewReplacer("\r\n ", "", "\r\n\t", "", "\n ", "", "\n\t", "")

func indexEWSContact(data string) ewsContactCard {
	c := ewsContactCard{fields: make(map[string]ewsCardField)}
	var emails []ewsCardField
	for data != "" {
		n := 0
		for {
			i := strings.IndexByte(data[n:], '\n')
			if i < 0 {
				n = len(data)
				break
			}
			n += i + 1
			if n == len(data) || data[n] != ' ' && data[n] != '\t' {
				break
			}
		}
		line := data[:n]
		data = data[n:]
		c.lines = append(c.lines, line)
		property, _, _ := strings.Cut(line, ";")
		property, _, _ = strings.Cut(property, ":")
		property = strings.ToUpper(property[strings.LastIndexByte(property, '.')+1:])
		key := contactCardNames[property]
		if key == "" && property != "TEL" && property != "EMAIL" {
			continue
		}
		logical := contactUnfold.Replace(strings.TrimRight(line, "\r\n"))
		head, value, ok := contactCut(logical, ':', true)
		if !ok {
			continue
		}
		f := ewsCardField{len(c.lines) - 1, head, value}
		_, params, _ := strings.Cut(head, ";")
		switch property {
		case "TEL":
			key = contactPhoneKey(params)
		case "EMAIL":
			// A sparse EWS dictionary has stable keys even after deleting
			// EmailAddress1. Unmarked CardDAV addresses retain their order.
			for params != "" {
				param, rest, _ := contactCut(params, ';', true)
				params = rest
				if k, v, _ := strings.Cut(param, "="); strings.EqualFold(k, "X-TAYGA-INDEX") && (v == "1" || v == "2" || v == "3") {
					key = "EmailAddress" + v
				}
			}
			if key == "" {
				emails = append(emails, f)
				continue
			}
		}
		if _, ok := c.fields[key]; key != "" && !ok {
			c.fields[key] = f
		}
	}
	for _, key := range contactEmailKeys {
		if _, ok := c.fields[key]; !ok && len(emails) > 0 {
			c.fields[key], emails = emails[0], emails[1:]
		}
	}
	if _, ok := c.fields["MobilePhone"]; !ok {
		if phone, ok := c.fields["OtherPhone"]; ok {
			c.fields["MobilePhone"] = phone
		}
	}
	delete(c.fields, "OtherPhone")
	return c
}

func ewsContactName(v map[string]string) string {
	return strings.Join(strings.Fields(v["GivenName"]+" "+v["MiddleName"]+" "+v["Surname"]), " ")
}

func (c ewsContactCard) values() map[string]string {
	v := make(map[string]string)
	for key, f := range c.fields {
		s := calendarPropertyTextReplacer.Replace(f.raw)
		if strings.HasSuffix(key, "Phone") && strings.HasPrefix(strings.ToLower(s), "tel:") {
			s = s[4:]
		}
		v[key] = s
	}
	name := contactComponents(c.fields["Name"].raw, 3)
	for i, key := range []string{"Surname", "GivenName", "MiddleName"} {
		v[key] = calendarPropertyTextReplacer.Replace(name[i])
	}
	org := contactComponents(c.fields["CompanyName"].raw, 2)
	v["CompanyName"] = calendarPropertyTextReplacer.Replace(org[0])
	if _, ok := c.fields["Department"]; !ok {
		v["Department"] = calendarPropertyTextReplacer.Replace(org[1])
	}
	if !contactFileAsMapping(v["FileAsMapping"]) {
		v["FileAsMapping"] = "None"
	}
	if !contactWebURL(v["BusinessHomePage"]) {
		delete(v, "BusinessHomePage")
	}
	return v
}

func ewsContactDisplayName(v map[string]string) string {
	name := ewsContactName(v)
	if name != "" && v["DisplayName"] == v["CompanyName"] {
		return name
	}
	return cmp.Or(v["DisplayName"], name, v["FileAs"], v["Subject"], v["EmailAddress1"], v["EmailAddress2"], v["EmailAddress3"], v["CompanyName"], v["Nickname"], v["MobilePhone"], v["BusinessPhone"], v["HomePhone"])
}

func ewsContactValues(data string) map[string]string {
	v := indexEWSContact(data).values()
	v["DisplayName"] = ewsContactDisplayName(v)
	v["FileAs"] = cmp.Or(v["FileAs"], v["DisplayName"])
	v["Subject"] = cmp.Or(v["Subject"], v["DisplayName"])
	return v
}

var contactPhoneHeads = map[string]string{
	"MobilePhone": "TEL;TYPE=CELL", "BusinessPhone": "TEL;TYPE=WORK", "HomePhone": "TEL;TYPE=HOME",
}

// Patch only the lines selected by the request. Structured name and company
// components stay escaped until their own slot is edited.
func applyEWSContactEdits(data string, changes contactEdits) (string, bool) {
	edits := changes.fields
	c := indexEWSContact(data)
	last := len(c.lines) - 1
	if last < 1 || !strings.EqualFold(strings.TrimSpace(c.lines[0]), "BEGIN:VCARD") ||
		!strings.EqualFold(strings.TrimSpace(c.lines[last]), "END:VCARD") {
		return "", false
	}
	nl := "\r\n"
	if !strings.HasSuffix(c.lines[0], nl) {
		nl = "\n"
	}
	var added strings.Builder
	put := func(key, head, raw string) {
		f, exists := c.fields[key]
		if exists {
			if raw == f.raw && head == f.head {
				return
			}
			if raw == "" {
				c.lines[f.line] = ""
			} else {
				c.lines[f.line] = head + ":" + raw + nl
			}
		} else if raw != "" {
			added.WriteString(head + ":" + raw + nl)
		}
	}

	if len(changes.properties) > 0 {
		encoded, ok := changes.properties.apply(c.fields["ContactMetadata"].raw, nl)
		if !ok {
			return "", false
		}
		put("ContactMetadata", contactMetadataHead, encoded)
	}
	v := c.values()
	oldName := ewsContactName(v)
	name := contactComponents(c.fields["Name"].raw, 5)
	nameChanged := false
	for i, key := range []string{"Surname", "GivenName", "MiddleName"} {
		if s, ok := edits[key]; ok {
			name[i] = icsEscape(s)
			nameChanged = true
		}
	}
	for key, s := range edits {
		v[key] = s
	}
	_, explicit := edits["DisplayName"]
	if nameChanged && !explicit && oldName == v["DisplayName"] {
		v["DisplayName"] = ""
	}
	if explicit || v["DisplayName"] == "" {
		edits["DisplayName"] = ewsContactDisplayName(v)
	}
	if nameChanged {
		put("Name", cmp.Or(c.fields["Name"].head, "N"), strings.Join(name, ";"))
	}

	// Some cards use ORG's second component, others X-DEPARTMENT.
	org := contactComponents(c.fields["CompanyName"].raw, 1)
	_, company := edits["CompanyName"]
	_, dept := edits["Department"]
	if dept && c.fields["Department"].head == "" && len(org) > 1 {
		org[1] = icsEscape(v["Department"])
		delete(edits, "Department")
		company = true
	}
	if company {
		if _, ok := edits["CompanyName"]; ok {
			org[0] = icsEscape(v["CompanyName"])
		}
		put("CompanyName", cmp.Or(c.fields["CompanyName"].head, "ORG"), strings.Join(org, ";"))
	}
	for _, head := range []string{"FN", "NICKNAME", "TITLE", "X-DEPARTMENT", "NOTE", "URL", "X-FILE-AS", "X-TAYGA-FILE-AS-MAPPING", "X-TAYGA-SUBJECT"} {
		key := contactCardNames[head]
		if s, ok := edits[key]; ok {
			if head != "URL" {
				s = icsEscape(s)
			}
			put(key, cmp.Or(c.fields[key].head, head), s)
		}
	}
	for _, key := range []string{"MobilePhone", "BusinessPhone", "HomePhone"} {
		if s, ok := edits[key]; ok {
			f := c.fields[key]
			if s != "" && (strings.HasPrefix(strings.ToLower(f.raw), "tel:") || strings.Contains(strings.ToUpper(f.head), ";VALUE=URI")) {
				s = "tel:" + s
			}
			put(key, cmp.Or(f.head, contactPhoneHeads[key]), icsEscape(s))
		}
	}
	gap := false
	for _, key := range contactEmailKeys {
		f := c.fields[key]
		head := cmp.Or(f.head, "EMAIL;TYPE=INTERNET")
		raw := f.raw
		if s, ok := edits[key]; ok {
			raw = icsEscape(s)
		}
		if raw == "" {
			gap = true
		} else if gap && !strings.Contains(strings.ToUpper(head), ";X-TAYGA-INDEX=") {
			head += ";X-TAYGA-INDEX=" + strings.TrimPrefix(key, "EmailAddress")
		}
		put(key, head, raw)
	}
	c.lines[last] = added.String() + c.lines[last]
	return strings.Join(c.lines, ""), true
}
