// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"strings"
	"testing"

	"github.com/tayga/tms/internal/storage"
)

func contactChange(id, key, updates string) string {
	return `<t:ItemChange><t:ItemId Id="` + id + `" ChangeKey="` + key + `"/><t:Updates>` + updates + `</t:Updates></t:ItemChange>`
}

func contactUpdate(changes string) string {
	return `<m:UpdateItem ConflictResolution="AutoResolve"><m:ItemChanges>` + changes + `</m:ItemChanges></m:UpdateItem>`
}

func contactSet(path, field string) string {
	return `<t:SetItemField>` + path + `<t:Contact>` + field + `</t:Contact></t:SetItemField>`
}

func contactDeleteField(path string) string {
	return `<t:DeleteItemField>` + path + `</t:DeleteItemField>`
}

func contactPath(key string) string {
	switch {
	case strings.HasSuffix(key, "Phone"):
		return `<t:IndexedFieldURI FieldURI="contacts:PhoneNumber" FieldIndex="` + key + `"/>`
	case strings.HasPrefix(key, "EmailAddress"):
		return `<t:IndexedFieldURI FieldURI="contacts:EmailAddress" FieldIndex="` + key + `"/>`
	case key == "Body":
		return `<t:FieldURI FieldURI="item:Body"/>`
	default:
		return `<t:FieldURI FieldURI="contacts:` + key + `"/>`
	}
}

func TestEWSContactNativeWrites(t *testing.T) {
	ctx, st, u, eas, _, book := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	soap := func(body string) *protocolNode {
		t.Helper()
		return calendarSOAP(t, h, ctx, u, body)
	}
	create := soap(`<m:CreateItem><m:SavedItemFolderId><t:DistinguishedFolderId Id="contacts"><t:Mailbox><t:EmailAddress>alice@example.com</t:EmailAddress></t:Mailbox></t:DistinguishedFolderId></m:SavedItemFolderId>
	<m:Items><t:Contact><t:ItemClass>IPM.Contact</t:ItemClass><t:Subject>Личный</t:Subject><t:Body BodyType="Text">Привет&#13;&#10;NOTE:one</t:Body>
	<t:FileAs>Петров, Иван</t:FileAs><t:FileAsMapping>LastCommaFirst</t:FileAsMapping><t:GivenName>Иван</t:GivenName><t:MiddleName>Иванович</t:MiddleName>
	<t:CompanyName>АО &amp; Ко</t:CompanyName><t:EmailAddresses><t:Entry Key="EmailAddress3">third@example.org</t:Entry><t:Entry Key="EmailAddress1">first@example.org</t:Entry><t:Entry Key="EmailAddress2">second@example.org</t:Entry></t:EmailAddresses>
	<t:PhoneNumbers><t:Entry Key="BusinessPhone">+100</t:Entry><t:Entry Key="HomePhone">+200</t:Entry><t:Entry Key="MobilePhone">+300</t:Entry></t:PhoneNumbers>
	<t:BusinessHomePage>https://example.org/a?b=1&amp;c=2</t:BusinessHomePage><t:Department>Продажи</t:Department><t:JobTitle>Инженер</t:JobTitle><t:Surname>Петров</t:Surname></t:Contact></m:Items></m:CreateItem>`)
	id, key := nodeAttr(create.find("ItemId"), "Id"), nodeAttr(create.find("ItemId"), "ChangeKey")
	if id == "" || key == "" || key == id {
		t.Fatal(create.render())
	}
	read := func(key string, want map[string]string) {
		t.Helper()
		o, err := st.GetAddressObjectByID(ctx, id)
		if err != nil || o.AddressBookID != book || key != ewsContactChangeKey(o) {
			t.Fatal(err, o)
		}
		got := soap(`<m:GetItem><m:ItemShape><t:BaseShape>AllProperties</t:BaseShape></m:ItemShape><m:ItemIds><t:ItemId Id="` + id + `"/></m:ItemIds></m:GetItem>`)
		card := got.find("Contact")
		if card == nil || nodeAttr(card.child("ItemId"), "ChangeKey") != key {
			t.Fatal(got.render())
		}
		values := map[string]string{}
		for _, c := range card.Children {
			values[c.Name.Local] = c.Text
			if c.Name.Local == "EmailAddresses" || c.Name.Local == "PhoneNumbers" {
				for _, entry := range c.Children {
					values[nodeAttr(entry, "Key")] = entry.Text
				}
			}
		}
		for field, value := range want {
			if values[field] != value {
				t.Fatalf("%s = %q, want %q; %s", field, values[field], value, card.render())
			}
		}
	}
	want := map[string]string{"FileAs": "Петров, Иван", "FileAsMapping": "LastCommaFirst", "Subject": "Личный", "DisplayName": "Иван Иванович Петров", "Body": "Привет\nNOTE:one", "EmailAddress1": "first@example.org", "EmailAddress2": "second@example.org", "EmailAddress3": "third@example.org", "BusinessPhone": "+100", "HomePhone": "+200", "MobilePhone": "+300", "BusinessHomePage": "https://example.org/a?b=1&c=2", "CompanyName": "АО & Ко", "JobTitle": "Инженер", "Department": "Продажи"}
	read(key, want)
	set := contactSet(contactPath("MobilePhone"), `<t:PhoneNumbers><t:Entry Key="MobilePhone">+301</t:Entry></t:PhoneNumbers>`) +
		contactSet(contactPath("EmailAddress2"), `<t:EmailAddresses><t:Entry Key="EmailAddress2">work@example.org</t:Entry></t:EmailAddresses>`) +
		contactSet(contactPath("Body"), `<t:Body BodyType="HTML">&lt;p&gt;Обновлено&lt;/p&gt;</t:Body>`) +
		contactDeleteField(contactPath("EmailAddress1")) + contactDeleteField(contactPath("HomePhone")) + contactDeleteField(contactPath("JobTitle"))
	update := contactUpdate(contactChange(id, key, set))
	response := soap(update)
	next := nodeAttr(response.find("ItemId"), "ChangeKey")
	if next == "" || next == key {
		t.Fatal(response.render())
	}
	want["MobilePhone"], want["EmailAddress2"], want["Body"] = "+301", "work@example.org", "Обновлено"
	want["HomePhone"], want["EmailAddress1"], want["JobTitle"] = "", "", ""
	read(next, want)
	remove := func(k string) string {
		return `<m:DeleteItem><m:ItemIds><t:ItemId Id="` + id + `" ChangeKey="` + k + `"/></m:ItemIds></m:DeleteItem>`
	}
	for _, request := range []string{update, remove(key)} {
		if got := soap(request); got.findValue("ResponseCode") != "ErrorIrresolvableConflict" {
			t.Fatal(got.render())
		}
	}
	foreign := *u
	foreign.ID = "other"
	for _, request := range []string{contactUpdate(contactChange(id, next, set)), remove(next), `<m:CreateItem><m:SavedItemFolderId><t:FolderId Id="` + book + `"/></m:SavedItemFolderId><m:Items><t:Contact><t:DisplayName>no</t:DisplayName></t:Contact></m:Items></m:CreateItem>`} {
		if got := calendarSOAP(t, h, ctx, &foreign, request); got.findValue("ResponseCode") != "ErrorAccessDenied" {
			t.Fatal(got.render())
		}
	}
	read(next, want)
	if got := soap(remove(next)); got.findValue("ResponseCode") != "NoError" {
		t.Fatal(got.render())
	}
	if cards, err := st.ListAddressObjects(ctx, book); err != nil || len(cards) != 0 {
		t.Fatal(cards, err)
	}
}

func TestEWSContactNativePreservesCardDAV(t *testing.T) {
	ctx, st, u, eas, _, book := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	raw := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:legacy\r\nFN:Оставить как есть\r\nN;LANGUAGE=ru:Иванов;Иван;Иван\\;ович;г-н;III\r\nORG:Альфа;Отдел;Секция\r\n" +
		"item1.EMAIL;TYPE=HOME:one@example.org\r\nitem1.X-ABLabel:_Home\r\nEMAIL;TYPE=work;PREF=2:two@example.org\r\n" +
		"TEL;TYPE=WORK,FAX:+123\r\nitem2.TEL;TYPE=\"voice,work\";VALUE=uri:tel:+124\r\nTEL;TYPE=home:+125\r\nTEL;TYPE=cell:+126\r\n" +
		"PHOTO;ENCODING=b:Z2V0\r\n IHRoYXQ=\r\nX-VENDOR;X-K=\"x:y\":abc\r\nNOTE:Keep\\nnotes\r\nEND:VCARD\r\n"
	o, err := st.UpsertAddressObject(ctx, &storage.AddressObject{AddressBookID: book, UID: "legacy", HrefName: "legacy.vcf", Data: raw})
	if err != nil {
		t.Fatal(err)
	}
	set := contactSet(contactPath("BusinessPhone"), `<t:PhoneNumbers><t:Entry Key="BusinessPhone">+901</t:Entry></t:PhoneNumbers>`) +
		contactSet(contactPath("GivenName"), `<t:GivenName>А; Б</t:GivenName>`) +
		contactSet(contactPath("CompanyName"), `<t:CompanyName>Бета</t:CompanyName>`) +
		contactSet(contactPath("EmailAddress2"), `<t:EmailAddresses><t:Entry Key="EmailAddress2">new@example.org</t:Entry></t:EmailAddresses>`)
	reply := calendarSOAP(t, h, ctx, u, contactUpdate(contactChange(o.ID, digest("contact-v2:"+o.ETag), set)))
	saved, err := st.GetAddressObjectByID(ctx, o.ID)
	want := strings.NewReplacer("tel:+124", "tel:+901", ";Иван;", `;А\; Б;`, "ORG:Альфа;", "ORG:Бета;", "two@example.org", "new@example.org").Replace(raw)
	if err != nil || saved.Data != want || saved.UID != o.UID || saved.HrefName != o.HrefName || nodeAttr(reply.find("ItemId"), "ChangeKey") != ewsContactChangeKey(saved) {
		t.Fatal(err, saved, reply.render())
	}
	if v := ewsContactValues(saved.Data); v["BusinessPhone"] != "+901" || v["MiddleName"] != "Иван;ович" || v["GivenName"] != "А; Б" || v["Department"] != "Отдел" {
		t.Fatal(v)
	}
}

func TestEWSContactNativeLegacyBatchesAndInvalidUpdates(t *testing.T) {
	ctx, st, u, eas, _, book := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	soap := func(body string) *protocolNode {
		t.Helper()
		return calendarSOAP(t, h, ctx, u, body)
	}
	trace := &requestTrace{}
	ctx = context.WithValue(ctx, traceKey{}, trace)
	got := soap(`<m:CreateItem><m:Items>
	<t:Contact xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:type="t:ContactItemType"><t:DisplayName>First</t:DisplayName><t:EmailAddresses><t:Entry>legacy@example.org</t:Entry></t:EmailAddresses><t:PhoneNumber>+001</t:PhoneNumber></t:Contact>
	<t:Contact><t:DisplayName>Second</t:DisplayName><t:EmailAddresses><t:Entry Key="EmailAddress3">only@example.org</t:Entry></t:EmailAddresses></t:Contact>
	<t:Contact><t:DisplayName>Rejected</t:DisplayName><t:ItemId Id="not-writable"/></t:Contact>
	</m:Items></m:CreateItem>`)
	if trace.EWSContactWrites != 3 {
		t.Fatalf("contact write attempts = %d, want 3", trace.EWSContactWrites)
	}
	messages := got.find("ResponseMessages").Children
	if len(messages) != 3 || messages[0].value("ResponseCode") != "NoError" || messages[1].value("ResponseCode") != "NoError" || messages[2].value("ResponseCode") != "ErrorInvalidPropertySet" {
		t.Fatal(got.render())
	}
	first, second := nodeAttr(messages[0].find("ItemId"), "Id"), nodeAttr(messages[1].find("ItemId"), "Id")
	secondKey := nodeAttr(messages[1].find("ItemId"), "ChangeKey")
	mobile := `<t:PhoneNumbers><t:Entry Key="MobilePhone">+1</t:Entry></t:PhoneNumbers>`
	for _, invalid := range []string{
		contactSet("", `<t:EmailAddresses/>`),
		contactSet("", `<t:PhoneNumbers/>`),
		contactSet(contactPath("HomePhone"), mobile),
		contactSet(contactPath("EmailAddress1"), mobile),
		contactSet(contactPath("MobilePhone"), mobile) + contactDeleteField(contactPath("MobilePhone")),
		contactSet(contactPath("MobilePhone"), strings.Replace(mobile, "+1", "+1&#13;&#10;X-NEW:bad", 1)),
		contactSet(contactPath("DisplayName"), `<t:DisplayName>bad&#13;END:VCARD</t:DisplayName>`),
		contactSet("", `<t:EmailAddresses><t:Entry Key="EmailAddress3">a@example.org</t:Entry><t:Entry Key="EmailAddress3">b@example.org</t:Entry></t:EmailAddresses>`),
		contactSet("", `<t:EmailAddress>bad</t:EmailAddress>`),
		contactSet("", `<t:BusinessHomePage>javascript:bad</t:BusinessHomePage>`),
		contactSet("", `<t:BusinessHomePage>https://user:pass@example.org/</t:BusinessHomePage>`),
		contactSet("", `<t:FileAsMapping>Unknown</t:FileAsMapping>`),
		contactSet("", `<t:ContactSource>ActiveDirectory</t:ContactSource>`),
		contactDeleteField(contactPath("ItemId")),
		contactDeleteField(`<t:ExtendedFieldURI PropertyTag="0x0FFF" PropertyType="Binary"/>`),
		contactDeleteField(`<t:IndexedFieldURI FieldURI="contacts:PhoneNumber" FieldIndex="EmailAddress1"/>`),
	} {
		set := contactSet(contactPath("Surname"), `<t:Surname>Must not persist</t:Surname>`) + invalid
		if result := soap(contactUpdate(contactChange(second, secondKey, set))); result.findValue("ResponseCode") != "ErrorInvalidPropertySet" {
			t.Fatal(invalid, result.render())
		}
	}
	change1 := contactChange(first, "", contactSet("", `<t:EmailAddress>updated@example.org</t:EmailAddress>`))
	change2 := contactChange(second, secondKey, contactSet(contactPath("BusinessPhone"), `<t:PhoneNumbers><t:Entry Key="BusinessPhone">+202</t:Entry></t:PhoneNumbers>`))
	change1 = strings.Replace(change1, "<t:Contact>", `<t:Contact xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:type="t:ContactItemType">`, 1)
	reply := soap(contactUpdate(change1 + change2))
	updates := reply.find("ResponseMessages").Children
	cards, err := st.ListAddressObjects(ctx, book)
	if err != nil || len(cards) != 2 || len(updates) != 2 {
		t.Fatal(err, cards, reply.render())
	}
	for i, id := range []string{first, second} {
		card, err := st.GetAddressObjectByID(ctx, id)
		if err != nil || nodeAttr(updates[i].find("ItemId"), "ChangeKey") != ewsContactChangeKey(card) {
			t.Fatal(err, reply.render())
		}
		v := ewsContactValues(card.Data)
		if i == 0 && (v["EmailAddress1"] != "updated@example.org" || v["MobilePhone"] != "+001" || v["DisplayName"] != "First") {
			t.Fatal(v)
		}
		if i == 1 && (v["EmailAddress1"] != "" || v["EmailAddress3"] != "only@example.org" || v["BusinessPhone"] != "+202" || v["Surname"] != "") {
			t.Fatal(v)
		}
	}
}

// A CardDAV edit after the EWS preflight must still win at the database write.
type contactRaceStore struct{ storage.Driver }

func (s contactRaceStore) SaveEWSContact(ctx context.Context, user string, o *storage.AddressObject, expected string, create, remove bool) (*storage.AddressObject, error) {
	other := *o
	other.Data = "BEGIN:VCARD\r\nVERSION:3.0\r\nFN:Concurrent\r\nEND:VCARD\r\n"
	if _, err := s.UpsertAddressObject(ctx, &other); err != nil {
		return nil, err
	}
	return s.Driver.(*storage.Store).SaveEWSContact(ctx, user, o, expected, create, remove)
}

func TestEWSContactNativeAtomicConflict(t *testing.T) {
	ctx, st, u, eas, _, book := syncFixture(t)
	h := &ewsHandler{store: contactRaceStore{st}, ms: eas.ms}
	o, err := st.UpsertAddressObject(ctx, &storage.AddressObject{AddressBookID: book, UID: "race", HrefName: "race.vcf", Data: "BEGIN:VCARD\r\nVERSION:3.0\r\nFN:Initial\r\nEND:VCARD\r\n"})
	if err != nil {
		t.Fatal(err)
	}
	body := contactUpdate(contactChange(o.ID, ewsContactChangeKey(o), contactSet(contactPath("DisplayName"), `<t:DisplayName>Outlook</t:DisplayName>`)))
	res := calendarSOAP(t, h, ctx, u, body)
	saved, err := st.GetAddressObjectByID(ctx, o.ID)
	if err != nil || res.findValue("ResponseCode") != "ErrorIrresolvableConflict" || ewsContactValues(saved.Data)["DisplayName"] != "Concurrent" {
		t.Fatal(err, res.render(), saved)
	}
}

func TestEWSContactCreateDefaultsAndPrivateRejections(t *testing.T) {
	ctx, st, u, eas, _, book := syncFixture(t)
	h := &ewsHandler{store: st, ms: eas.ms}
	trace := &requestTrace{}
	ctx = context.WithValue(ctx, traceKey{}, trace)
	create := func(fields string) string {
		return calendarSOAP(t, h, ctx, u, `<m:CreateItem><m:Items><t:Contact><t:GivenName>PrivateName</t:GivenName>`+fields+`</t:Contact></m:Items></m:CreateItem>`).findValue("ResponseCode")
	}
	defaults := `<t:Sensitivity>Normal</t:Sensitivity><t:Importance>Normal</t:Importance><t:ReminderIsSet>false</t:ReminderIsSet><t:EmailAddresses/><t:PhoneNumbers/><t:ImAddresses/><t:PhysicalAddresses/><t:Categories/><t:PostalAddressIndex>None</t:PostalAddressIndex>`
	if got := create(defaults); got != "NoError" {
		t.Fatal(got)
	}
	if got := create(`<t:PrivateTag>PrivateText</t:PrivateTag><t:ExtendedProperty><t:ExtendedFieldURI DistinguishedPropertySetId="Common" PropertyName="PrivateKey" PropertyType="String"/><t:Value>PrivateValue</t:Value></t:ExtendedProperty><t:ExtendedProperty><t:ExtendedFieldURI DistinguishedPropertySetId="Common" PropertyId="34051" PropertyType="Boolean"/><t:Value>false</t:Value></t:ExtendedProperty>`); got != "ErrorInvalidPropertySet" {
		t.Fatal(got)
	}
	log := strings.Join(trace.EWSRejectedContactFields, ",")
	if !strings.Contains(log, "GivenName") || !strings.Contains(log, "Common:34051:Boolean") || strings.Contains(log, "Private") {
		t.Fatal(log)
	}
	for _, bad := range []string{`<t:Sensitivity>Private</t:Sensitivity>`, `<t:ReminderIsSet>true</t:ReminderIsSet>`, `<t:Categories><t:String>keep</t:String></t:Categories>`, defaults + defaults} {
		if got := create(bad); got != "ErrorInvalidPropertySet" {
			t.Fatal(got)
		}
	}
	cards, err := st.ListAddressObjects(ctx, book)
	if err != nil || len(cards) != 1 || !strings.Contains(cards[0].Data, "FN:PrivateName") {
		t.Fatal(err, len(cards))
	}
}
