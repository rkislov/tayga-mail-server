package flowsync

import (
	"testing"

	"github.com/tayga/tms/internal/storage"
)

func TestEWSVacationRoundTrip(t *testing.T) {
	ctx, store, owner, eas, _, _ := syncFixture(t)
	handler := &ewsHandler{store: store, ms: eas.ms}
	get := func(address string) *protocolNode {
		return calendarSOAP(t, handler, ctx, owner, `<m:GetUserOofSettingsRequest><t:Mailbox><t:Address>`+
			address+`</t:Address></t:Mailbox></m:GetUserOofSettingsRequest>`)
	}
	set := func(settings string) *protocolNode {
		return calendarSOAP(t, handler, ctx, owner, `<m:SetUserOofSettingsRequest><t:Mailbox><t:Address>`+
			owner.Email+`</t:Address></t:Mailbox><t:UserOofSettings>`+settings+`</t:UserOofSettings></m:SetUserOofSettingsRequest>`)
	}
	if got := get(owner.Email); got.find("OofSettings").value("OofState") != storage.VacationDisabled {
		t.Fatal(got.render())
	}
	assertEWSCode(t, get("other@example.com"), "ErrorAccessDenied")
	text := `&lt;html&gt;&lt;body&gt;В отпуске &amp;amp; без связи.&lt;br&gt;Вернусь 21 декабря.&lt;/body&gt;&lt;/html&gt;`
	dates := `<t:Duration><t:StartTime>2026-12-14T09:30:00+03:00</t:StartTime><t:EndTime>2026-12-21T11:00:00+03:00</t:EndTime></t:Duration>`
	body := `<t:OofState>Scheduled</t:OofState><t:ExternalAudience>Known</t:ExternalAudience>` + dates +
		`<t:InternalReply><t:Message>` + text + `</t:Message></t:InternalReply><t:ExternalReply><t:Message>Away.</t:Message></t:ExternalReply>`
	setResponse := set(body)
	assertEWSCode(t, setResponse, "NoError")
	if setResponse.find("SetUserOofSettingsResponse").child("ResponseMessage") == nil {
		t.Fatal(setResponse.render())
	}
	got := get(owner.Email)
	assertEWSCode(t, got, "NoError")
	if audience := got.find("AllowExternalOof"); audience == nil ||
		audience.Name.Space != "http://schemas.microsoft.com/exchange/services/2006/messages" || audience.Text != "All" {
		t.Fatal(got.render())
	}
	settings := got.find("OofSettings")
	if settings.Name.Space != ewsTypesNS ||
		settings.value("OofState") != storage.VacationScheduled ||
		settings.value("ExternalAudience") != storage.VacationKnown ||
		settings.child("Duration").value("StartTime") != "2026-12-14T06:30:00Z" ||
		settings.child("Duration").value("EndTime") != "2026-12-21T08:00:00Z" ||
		settings.child("InternalReply").value("Message") != "<html><body>В отпуске &amp; без связи.<br>Вернусь 21 декабря.</body></html>" ||
		settings.child("ExternalReply").value("Message") != "Away." {
		t.Fatal(got.render())
	}
	assertEWSCode(t, set(`<t:OofState>Scheduled</t:OofState>`), "ErrorInvalidScheduledOofDuration")
	assertEWSCode(t, set(`<t:OofState>Disabled</t:OofState>`), "NoError")
	if got := get(owner.Email).find("OofSettings"); got.value("OofState") != storage.VacationDisabled ||
		got.child("InternalReply").value("Message") != settings.child("InternalReply").value("Message") ||
		got.child("Duration").value("StartTime") != "2026-12-14T06:30:00Z" {
		t.Fatal(got.render())
	}
}
