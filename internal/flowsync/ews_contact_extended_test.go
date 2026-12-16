// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"encoding/base64"
	"strings"
	"testing"
)

// The Mac trace identifies the structure of the three updates, not the
// private property name or its value. Use synthetic metadata throughout.
const contactTestSelector = `<t:ExtendedFieldURI DistinguishedPropertySetId="PublicStrings" PropertyName="ContactReference" PropertyType="String"/>`

func contactTestProperty(uri, value string) string {
	return `<t:ExtendedProperty>` + uri + `<t:Value>` + xmlEscape(value) + `</t:Value></t:ExtendedProperty>`
}

func contactTestCreate(fields string) string {
	return `<m:CreateItem><m:SavedItemFolderId><t:DistinguishedFolderId Id="contacts"/></m:SavedItemFolderId><m:Items><t:Contact>` +
		fields + `<t:GivenName>Анна</t:GivenName></t:Contact></m:Items></m:CreateItem>`
}

func TestEWSContactExtendedMacUpdate(t *testing.T) {
	ctx, st, u, eas, _, book := syncFixture(t)
	soap := func(body string) *protocolNode {
		t.Helper()
		// A new handler on every request verifies the metadata survives a reload.
		return calendarSOAP(t, &ewsHandler{store: st, ms: eas.ms}, ctx, u, body)
	}
	create := soap(contactTestCreate(""))
	id, key := nodeAttr(create.find("ItemId"), "Id"), nodeAttr(create.find("ItemId"), "ChangeKey")
	if id == "" || key == "" || create.findValue("ResponseCode") != "NoError" {
		t.Fatal(create.render())
	}
	update := func(edits string) {
		t.Helper()
		reply := soap(contactUpdate(contactChange(id, key, edits)))
		next := nodeAttr(reply.find("ItemId"), "ChangeKey")
		if reply.findValue("ResponseCode") != "NoError" || nodeAttr(reply.find("ItemId"), "Id") != id || next == "" || next == key {
			t.Fatal(reply.render())
		}
		key = next
	}
	check := func(want, title string) {
		t.Helper()
		o, err := st.GetAddressObjectByID(ctx, id)
		if err != nil || o.AddressBookID != book || ewsContactChangeKey(o) != key {
			t.Fatal(err, o)
		}
		got := soap(`<m:GetItem><m:ItemShape><t:BaseShape>AllProperties</t:BaseShape><t:AdditionalProperties>` +
			contactTestSelector + `</t:AdditionalProperties></m:ItemShape><m:ItemIds><t:ItemId Id="` + id + `"/></m:ItemIds></m:GetItem>`)
		c := got.find("Contact")
		if got.findValue("ResponseCode") != "NoError" || c == nil || nodeAttr(c.child("ItemId"), "ChangeKey") != key ||
			c.value("GivenName") != "Анна" || c.value("CompanyName") != "Сосна & Ко" || c.value("JobTitle") != title {
			t.Fatal(got.render())
		}
		email := c.child("EmailAddresses").child("Entry")
		if nodeAttr(email, "Key") != "EmailAddress1" || email.Text != "anna@example.org" {
			t.Fatal(c.render())
		}
		var properties int
		for _, field := range c.Children {
			if field.Name.Local != "ExtendedProperty" {
				continue
			}
			properties++
			path := field.child("ExtendedFieldURI")
			if nodeAttr(path, "DistinguishedPropertySetId") != "PublicStrings" || nodeAttr(path, "PropertyName") != "ContactReference" ||
				nodeAttr(path, "PropertyType") != "String" || field.value("Value") != want {
				t.Fatal(field.render())
			}
		}
		if want == "" && properties != 0 || want != "" && properties != 1 {
			t.Fatal(c.render())
		}
	}
	const value = "  Синтетика <keep> & ;,\nNOTE:opaque  "
	set := contactSet(contactTestSelector, contactTestProperty(contactTestSelector, value))
	update(set +
		contactSet(contactPath("CompanyName"), `<t:CompanyName>Сосна &amp; Ко</t:CompanyName>`) +
		contactSet(contactPath("EmailAddress1"), `<t:EmailAddresses><t:Entry Key="EmailAddress1">anna@example.org</t:Entry></t:EmailAddresses>`))
	check(value, "")
	oldKey := key
	update(contactSet(contactPath("JobTitle"), `<t:JobTitle>Инженер</t:JobTitle>`))
	check(value, "Инженер")
	remove := contactDeleteField(contactTestSelector)
	if stale := soap(contactUpdate(contactChange(id, oldKey, remove))); stale.findValue("ResponseCode") != "ErrorIrresolvableConflict" {
		t.Fatal(stale.render())
	}
	check(value, "Инженер")
	update(remove)
	check("", "Инженер")
}

func TestEWSContactExtendedCreate(t *testing.T) {
	ctx, st, u, eas, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	created := calendarSOAP(t, h, ctx, u, contactTestCreate(contactTestProperty(contactTestSelector, "created")))
	id := nodeAttr(created.find("ItemId"), "Id")
	if id == "" || created.findValue("ResponseCode") != "NoError" {
		t.Fatal(created.render())
	}
	get := func(want string) {
		t.Helper()
		doc := calendarSOAP(t, h, ctx, u, `<m:GetItem><m:ItemShape><t:BaseShape>AllProperties</t:BaseShape><t:AdditionalProperties>`+
			contactTestSelector+`</t:AdditionalProperties></m:ItemShape><m:ItemIds><t:ItemId Id="`+id+`"/></m:ItemIds></m:GetItem>`)
		prop := doc.find("ExtendedProperty")
		if prop == nil || prop.value("Value") != want || doc.findValue("GivenName") != "Анна" {
			t.Fatal(doc.render())
		}
	}
	get("created")
	key := nodeAttr(created.find("ItemId"), "ChangeKey")
	change := contactSet(contactTestSelector, contactTestProperty(contactTestSelector, "replaced"))
	updated := calendarSOAP(t, h, ctx, u, contactUpdate(contactChange(id, key, change)))
	if updated.findValue("ResponseCode") != "NoError" || nodeAttr(updated.find("ItemId"), "ChangeKey") == key {
		t.Fatal(updated.render())
	}
	get("replaced")
}

func TestEWSContactExtendedRejectsInvalidUpdatesAtomically(t *testing.T) {
	ctx, st, u, eas, _, book := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	created := calendarSOAP(t, h, ctx, u, contactTestCreate(""))
	id, key := nodeAttr(created.find("ItemId"), "Id"), nodeAttr(created.find("ItemId"), "ChangeKey")
	before, err := st.GetAddressObjectByID(ctx, id)
	if err != nil {
		t.Fatal(created.render(), err)
	}
	prefix := contactSet(contactPath("CompanyName"), `<t:CompanyName>Must not persist</t:CompanyName>`)
	valid := contactSet(contactTestSelector, contactTestProperty(contactTestSelector, "1"))
	other := strings.Replace(contactTestSelector, "ContactReference", "DifferentName", 1)
	kind := strings.Replace(contactTestSelector, `PropertyType="String"`, `PropertyType="Integer"`, 1)
	reserved := `<t:ExtendedFieldURI PropertySetId="` + strings.ToUpper(taygaPropertySet) + `" PropertyName="ContactReference" PropertyType="String"/>`
	tag := `<t:ExtendedFieldURI PropertyTag="0x0FFF" PropertyType="Binary"/>`
	for name, edits := range map[string]string{
		"name mismatch":    contactSet(contactTestSelector, contactTestProperty(other, "1")),
		"type mismatch":    contactSet(contactTestSelector, contactTestProperty(kind, "1")),
		"wrong value type": contactSet(kind, contactTestProperty(kind, "not an integer")),
		"duplicate set":    valid + valid,
		"set and delete":   valid + contactDeleteField(contactTestSelector),
		"duplicate value":  contactSet(contactTestSelector, `<t:ExtendedProperty>`+contactTestSelector+`<t:Value>a</t:Value><t:Value>b</t:Value></t:ExtendedProperty>`),
		"reserved":         contactSet(reserved, contactTestProperty(reserved, "1")),
		"reserved delete":  contactDeleteField(reserved),
		"numeric tag":      contactSet(tag, contactTestProperty(tag, "QQ==")),
		"numeric delete":   contactDeleteField(tag),
	} {
		t.Run(name, func(t *testing.T) {
			got := calendarSOAP(t, h, ctx, u, contactUpdate(contactChange(id, key, prefix+edits)))
			if got.findValue("ResponseCode") != "ErrorInvalidPropertySet" {
				t.Fatal(got.render())
			}
			after, err := st.GetAddressObjectByID(ctx, id)
			if err != nil || after.Data != before.Data || after.ETag != before.ETag {
				t.Fatal("invalid update changed the card", err, after)
			}
		})
	}
	prop := contactTestProperty(contactTestSelector, "1")
	for _, fields := range []string{prop + prop, contactTestProperty(reserved, "1"), contactTestProperty(tag, "QQ==")} {
		got := calendarSOAP(t, h, ctx, u, contactTestCreate(fields))
		if got.findValue("ResponseCode") != "ErrorInvalidPropertySet" {
			t.Fatal(got.render())
		}
	}
	cards, err := st.ListAddressObjects(ctx, book)
	if err != nil || len(cards) != 1 {
		t.Fatal(err, len(cards))
	}
}

func TestEWSContactExtendedCardDAVInput(t *testing.T) {
	valid := contactTestProperty(contactTestSelector, "stored")
	for _, bad := range []string{
		`<ItemId Id="not-an-extended-property"/>`,
		strings.ReplaceAll(valid, "ExtendedProperty", "ItemId"),
		strings.Replace(valid, `DistinguishedPropertySetId="PublicStrings"`, `PropertySetId="`+taygaPropertySet+`"`, 1),
		strings.Replace(valid, `PropertyType="String"`, `PropertyType="String Integer"`, 1),
		valid + valid,
		contactTestProperty(contactTestSelector, strings.Repeat("x", 16385)),
	} {
		raw := base64.StdEncoding.EncodeToString([]byte("<Properties>" + bad + "</Properties>"))
		if _, ok := readContactProperties(raw); ok {
			t.Fatal("untrusted property accepted")
		}
	}
	if _, ok := readContactProperties(strings.Repeat("a", 90000)); ok {
		t.Fatal("too large")
	}
	if _, ok := readContactProperties("invalid!"); ok {
		t.Fatal("malformed metadata")
	}
}

func TestEWSContactExtendedMacReplaceEmail(t *testing.T) {
	ctx, st, u, eas, _, _ := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	soap := func(body string) *protocolNode {
		t.Helper()
		return calendarSOAP(t, h, ctx, u, body)
	}
	address := func(key, value string) string {
		return `<t:EmailAddresses><t:Entry Key="` + key + `">` + value + `</t:Entry></t:EmailAddresses>`
	}
	create := soap(contactTestCreate(`<t:Body BodyType="Text">Keep notes</t:Body><t:CompanyName>Before</t:CompanyName>` +
		address("EmailAddress1", "old@example.org") +
		`<t:PhoneNumbers><t:Entry Key="MobilePhone">+12345</t:Entry></t:PhoneNumbers>`))
	id, key := nodeAttr(create.find("ItemId"), "Id"), nodeAttr(create.find("ItemId"), "ChangeKey")
	if id == "" || key == "" || create.findValue("ResponseCode") != "NoError" {
		t.Fatal(create.render())
	}
	path := contactPath("EmailAddress1")
	remove := func(entryKey, value string) string {
		return `<t:DeleteItemField>` + path + `<t:Contact>` + address(entryKey, value) + `</t:Contact></t:DeleteItemField>`
	}
	// Outlook for Mac sends both a selector and a matching empty dictionary
	// entry on deletion, followed by a set of that same slot on replacement.
	prefix := contactSet(contactTestSelector, contactTestProperty(contactTestSelector, "updated")) +
		contactSet(contactPath("CompanyName"), `<t:CompanyName>After</t:CompanyName>`)
	clear := remove("EmailAddress1", "")
	set := contactSet(path, address("EmailAddress1", "new@example.org"))
	before, err := st.GetAddressObjectByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for name, edits := range map[string]string{
		"nonempty delete":   remove("EmailAddress1", "old@example.org") + set,
		"mismatched delete": remove("EmailAddress2", "") + set,
		"set before delete": set + clear,
	} {
		t.Run(name, func(t *testing.T) {
			reply := soap(contactUpdate(contactChange(id, key, prefix+edits)))
			if reply.findValue("ResponseCode") != "ErrorInvalidPropertySet" {
				t.Fatal(reply.render())
			}
			after, err := st.GetAddressObjectByID(ctx, id)
			if err != nil || after.Data != before.Data || after.ETag != before.ETag {
				t.Fatal("invalid replacement changed the card", err, after)
			}
		})
	}
	apply := func(edits, wantEmail string) {
		t.Helper()
		reply := soap(contactUpdate(contactChange(id, key, edits)))
		next := nodeAttr(reply.find("ItemId"), "ChangeKey")
		if reply.findValue("ResponseCode") != "NoError" || nodeAttr(reply.find("ItemId"), "Id") != id || next == "" || next == key {
			t.Fatal(reply.render())
		}
		key = next
		got := soap(`<m:GetItem><m:ItemShape><t:BaseShape>AllProperties</t:BaseShape><t:AdditionalProperties>` +
			contactTestSelector + `</t:AdditionalProperties></m:ItemShape><m:ItemIds><t:ItemId Id="` + id + `"/></m:ItemIds></m:GetItem>`)
		card := got.find("Contact")
		if card == nil || nodeAttr(card.child("ItemId"), "ChangeKey") != key ||
			card.value("GivenName") != "Анна" || card.value("Body") != "Keep notes" ||
			card.child("PhoneNumbers").value("Entry") != "+12345" || card.value("CompanyName") != "After" ||
			card.child("ExtendedProperty").value("Value") != "updated" {
			t.Fatal(got.render())
		}
		emails := card.child("EmailAddresses")
		if wantEmail == "" {
			if emails != nil && len(emails.Children) != 0 {
				t.Fatal(card.render())
			}
		} else if emails == nil || len(emails.Children) != 1 || nodeAttr(emails.child("Entry"), "Key") != "EmailAddress1" || emails.value("Entry") != wantEmail {
			t.Fatal(card.render())
		}
	}
	apply(prefix+clear+set, "new@example.org")
	apply(clear, "")
}
