// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tayga/tms/internal/config"
)

const sampleChange = `{"summary":"Тест & зал","location":"Офис","start":"2026-12-23T09:00:00Z","end":"2026-12-23T10:00:00Z"}`

func remoteVersion(t *testing.T, f *fileFixture, id string) (string, string) {
	t.Helper()
	var list struct{ Calendars []calendarSubscription }
	w := f.call(0, "GET", subPath, "", 200)
	if json.Unmarshal(w.Body.Bytes(), &list) != nil || strings.Contains(w.Body.String(), "private-") {
		t.Fatal("invalid snapshot or private data")
	}
	for _, sub := range list.Calendars {
		if sub.ID == id && sub.Writable && len(sub.Events) > 0 {
			e := sub.Events[0]
			version, _ := e["etag"].(string)
			if version == "" {
				t.Fatal("missing validator")
			}
			return subPath + "/" + id + "/events/" + e["id"].(string), version
		}
	}
	t.Fatal("no writable calendar event")
	return "", ""
}

func TestRemoteCalDAVWrite(t *testing.T) {
	var version atomic.Int32
	version.Store(1)
	var writes atomic.Int32
	var unavailable atomic.Bool
	start := time.Now().UTC().Truncate(24 * time.Hour).Add(36 * time.Hour)
	wire := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Test\r\nBEGIN:VEVENT\r\nUID:test-series\r\nDTSTAMP:20261222T090000Z\r\nSUMMARY:One\r\nDTSTART:" + start.Format("20060102T150405Z") + "\r\nDTEND:" + start.Add(time.Hour).Format("20060102T150405Z") + "\r\nRRULE:FREQ=DAILY;COUNT=3\r\nX-LOCAL:keep\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	f, u := calendarTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		tag := fmt.Sprintf(`"private-%d"`, version.Load())
		if r.Method == "REPORT" {
			if unavailable.Load() {
				w.WriteHeader(503)
				return
			}
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(207)
			fmt.Fprintf(w, `<d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:response><d:href>/dav/item.ics</d:href><d:propstat><d:prop><d:getetag>%s</d:getetag><c:calendar-data>%s</c:calendar-data></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`, tag, wire)
			return
		}
		if r.Header.Get("If-None-Match") == "*" && r.Method == "PUT" && davMember("/dav/", r.URL.Path) {
			writes.Add(1)
			w.WriteHeader(201)
			return
		}
		if r.URL.Path != "/dav/item.ics" {
			t.Error("wrong resource")
		}
		if r.Header.Get("If-Match") != tag {
			w.WriteHeader(412)
			return
		}
		switch r.Method {
		case "GET":
			w.Header().Set("ETag", tag)
			io.WriteString(w, wire)
		case "PUT":
			data, _ := io.ReadAll(r.Body)
			for _, key := range []string{"X-LOCAL:keep", "RRULE:", "RECURRENCE-ID", "STATUS:CANCELLED"} {
				if !strings.Contains(string(data), key) {
					t.Errorf("missing %s", key)
				}
			}
			writes.Add(1)
			version.Add(1)
			w.WriteHeader(204)
		default:
			t.Error("attempted to delete series")
			w.WriteHeader(405)
		}
	})
	id := remoteCreate(t, f, "caldav", u, "/dav/")
	path := subPath + "/" + id + "/events"
	f.call(0, "POST", path, sampleChange, 403)
	f.call(1, "POST", subPath+"?action=access&id="+id, `{"writable":true}`, 404)
	f.call(0, "POST", subPath+"?action=access&id="+id, `{"writable":true}`, 204)
	target, tag := remoteVersion(t, f, id)
	f.call(1, "PUT", target, sampleChange, 404, "If-Match", tag)
	f.call(0, "PUT", target, sampleChange, 428)
	f.call(0, "DELETE", target, "", 412, "If-Match", `"stale"`)
	version.Add(1)
	f.call(0, "DELETE", target, "", 412, "If-Match", tag)
	f.call(0, "POST", subPath+"?action=refresh&id="+id, "", 204)
	target, tag = remoteVersion(t, f, id)
	f.call(0, "DELETE", target, "", 200, "If-Match", tag)
	f.call(0, "DELETE", target, "", 412, "If-Match", tag)
	unavailable.Store(true)
	pending := f.call(0, "POST", path, sampleChange, 202)
	if !strings.Contains(pending.Body.String(), "refresh_pending") || writes.Load() != 2 {
		t.Fatal("ambiguous create")
	}
	if davMember("/dav/", "/dav/../item") || davMember("/dav/", "/dav/private/item") || davMember("/dav/", "/dav2/file") {
		t.Fatal("out of collection")
	}
}

func TestRemoteExchangeWrite(t *testing.T) {
	var version, changes atomic.Int32
	version.Store(1)
	f, u := calendarTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		action := strings.TrimPrefix(strings.Trim(r.Header.Get("SOAPAction"), `"`), ewsAction)
		data, _ := io.ReadAll(r.Body)
		if xml.Unmarshal(data, new(struct{})) != nil {
			t.Error("invalid SOAP XML")
		}
		item := fmt.Sprintf(`<t:Items><t:CalendarItem><t:ItemId Id="private-item" ChangeKey="private-key-%d"/><t:UID>uid</t:UID><t:Subject>Call</t:Subject><t:Start>2026-12-23T09:00:00Z</t:Start><t:End>2026-12-23T10:00:00Z</t:End></t:CalendarItem></t:Items>`, version.Load())
		switch action {
		case "FindItem":
			item = `<m:RootFolder IncludesLastItemInRange="true">` + item + `</m:RootFolder>`
		case "GetItem":
		case "DeleteItem", "UpdateItem", "CreateItem":
			if !strings.Contains(string(data), "SendToNone") || action != "DeleteItem" && !strings.Contains(string(data), "Тест &amp; зал") || action == "UpdateItem" && !strings.Contains(string(data), "NeverOverwrite") {
				t.Error("wrong write")
			}
			changes.Add(1)
			version.Add(1)
		default:
			t.Error("unexpected EWS action")
		}
		fmt.Fprintf(w, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" xmlns:m="m" xmlns:t="t"><s:Body><m:%[1]sResponse><m:ResponseMessages><m:%[1]sResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode>%[2]s</m:%[1]sResponseMessage></m:ResponseMessages></m:%[1]sResponse></s:Body></s:Envelope>`, action, item)
	})
	id := remoteCreate(t, f, "exchange", u, "")
	f.call(0, "POST", subPath+"?action=access&id="+id, `{"writable":true}`, 204)
	f.call(0, "POST", subPath+"/"+id+"/events", sampleChange, 200)
	target, tag := remoteVersion(t, f, id)
	f.call(0, "PUT", target, sampleChange, 200, "If-Match", tag)
	f.call(0, "DELETE", target, "", 412, "If-Match", tag)
	target, tag = remoteVersion(t, f, id)
	version.Add(1)
	f.call(0, "DELETE", target, "", 412, "If-Match", tag)
	f.call(0, "POST", subPath+"?action=refresh&id="+id, "", 204)
	target, tag = remoteVersion(t, f, id)
	f.call(0, "DELETE", target, "", 200, "If-Match", tag)
	if changes.Load() != 3 {
		t.Fatal(changes.Load())
	}
}

func TestCalendarOAuthGraph(t *testing.T) {
	f := newFileFixture(t)
	f.s.cfg.HTTP.PublicURL = "https://tayga.example.test"
	f.s.cfg.Server.SecretsKey = "test-only-calendar-connection"
	f.s.cfg.CalendarOAuth = map[string]config.CalendarOAuthProvider{"Office": {Kind: "graph", ClientID: "app"}}
	var challenge string
	var refreshed, badLink bool
	writes := map[string]bool{}
	f.s.calendarHTTPClient = func() *http.Client {
		return &http.Client{Transport: subscriptionRoundTrip(func(r *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Host == "login.microsoftonline.com" {
				if err := r.ParseForm(); err != nil {
					t.Fatal(err)
				}
				if r.Form.Get("grant_type") == "authorization_code" {
					hash := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
					if r.Form.Get("code") != "local-code" || base64.RawURLEncoding.EncodeToString(hash[:]) != challenge {
						t.Fatal("PKCE")
					}
					io.WriteString(w, `{"access_token":"private-original","refresh_token":"private-renew","token_type":"Bearer","expires_in":3600}`)
				} else {
					if r.Form.Get("refresh_token") != "private-renew" {
						t.Fatal("refresh grant")
					}
					refreshed = true
					io.WriteString(w, `{"access_token":"private-new","refresh_token":"private-rotated","token_type":"Bearer","expires_in":3600}`)
				}
				return w.Result(), nil
			}
			bearer := "Bearer private-original"
			if refreshed {
				bearer = "Bearer private-new"
			}
			if r.URL.Host != "graph.microsoft.com" || r.Header.Get("Authorization") != bearer {
				t.Fatal("unexpected graph destination or token")
			}
			switch r.URL.Path {
			case "/v1.0/me/calendars":
				io.WriteString(w, `{"value":[{"id":"work","name":"Работа"}]}`)
			case "/v1.0/me/calendars/work/calendarView":
				if badLink {
					io.WriteString(w, `{"value":[],"@odata.nextLink":"https://other.invalid/follow"}`)
				} else if r.URL.Query().Get("page") != "2" {
					io.WriteString(w, `{"value":[],"@odata.nextLink":"https://graph.microsoft.com/v1.0/me/calendars/work/calendarView?page=2"}`)
				} else {
					io.WriteString(w, `{"value":[{"id":"private-item","@odata.etag":"W/\"private-tag\"","subject":"Встреча","iCalUId":"event","type":"exception","originalStart":"2026-12-21T11:00:00Z","start":{"dateTime":"2026-12-23T09:00:00.0000000","timeZone":"UTC"},"end":{"dateTime":"2026-12-23T10:00:00.0000000","timeZone":"UTC"}}]}`)
				}
			case "/v1.0/me/calendars/work/events", "/v1.0/me/calendars/work/events/private-item":
				if r.Method != "POST" && r.Header.Get("If-Match") != `W/"private-tag"` {
					t.Fatal("lost version")
				}
				writes[r.Method] = true
				w.WriteHeader(204)
			default:
				t.Fatal("unexpected Graph resource")
			}
			return w.Result(), nil
		})}
	}
	start := f.call(0, "POST", calendarOAuthPath+"start", `{"provider":"Office"}`, 200)
	var a struct{ Flow, URL string }
	if json.Unmarshal(start.Body.Bytes(), &a) != nil {
		t.Fatal("start")
	}
	u, _ := url.Parse(a.URL)
	challenge = u.Query().Get("code_challenge")
	if challenge == "" || u.Query().Get("state") != a.Flow || u.Query().Get("code_challenge_method") != "S256" {
		t.Fatal("invalid authorization URL")
	}
	cookie := start.Result().Cookies()[0]
	if !cookie.Secure || !cookie.HttpOnly {
		t.Fatal("cookie flags")
	}
	cb := calendarOAuthPath + "callback?code=local-code&state=" + a.Flow
	f.call(-1, "GET", cb, "", 400)
	f.call(-1, "GET", cb, "", 200, "Cookie", cookie.Name+"="+cookie.Value)
	f.call(-1, "GET", cb, "", 400, "Cookie", cookie.Name+"="+cookie.Value)
	body := fmt.Sprintf(`{"flow":"%s","kind":"graph","provider":"Office","auth":"oauth2","collection":"work","display_name":"Офис","writable":true}`, a.Flow)
	f.call(1, "POST", calendarOAuthPath+"status", body, 404)
	f.call(0, "POST", calendarOAuthPath+"status", body, 200)
	f.call(0, "POST", subPath+"?action=discover", body, 200)
	f.call(1, "POST", subPath, body, 400)
	f.call(0, "POST", subPath, body, 201)
	f.call(0, "POST", subPath, body, 400)
	subs, err := f.s.subscriptionSources(t.Context(), f.users[0])
	if err != nil || len(subs) != 1 {
		t.Fatal("graph subscription")
	}
	sub := subs[0]
	conn, err := f.s.openConnection(&sub)
	if err != nil || conn.Token == nil {
		t.Fatal("saved grant")
	}
	conn.Token.Expiry = time.Now().Add(-time.Hour)
	if f.s.sealConnection(&sub, conn) != nil || f.s.saveSubscription(t.Context(), sub) != nil {
		t.Fatal("expire grant")
	}
	id := sub.ID
	target, tag := remoteVersion(t, f, id)
	f.call(0, "PUT", target, sampleChange, 200, "If-Match", tag)
	f.call(0, "POST", subPath+"/"+id+"/events", sampleChange, 200)
	f.call(0, "DELETE", target, "", 200, "If-Match", tag)
	if !refreshed || !writes["PATCH"] || !writes["POST"] || !writes["DELETE"] {
		t.Fatal("graph changes")
	}
	badLink = true
	f.call(0, "POST", subPath+"?action=refresh&id="+id, "", 502)
	raw, _, _ := f.s.store.GetSetting(t.Context(), subscriptionPrefix+id)
	if strings.Contains(raw, "private-") {
		t.Fatal("unencrypted token")
	}
	remoteVersion(t, f, id)
}

func TestCalendarOAuthDAVAndExchange(t *testing.T) {
	for _, kind := range []string{"exchange", "caldav"} {
		t.Run(kind, func(t *testing.T) {
			f := newFileFixture(t)
			f.s.cfg.HTTP.PublicURL = "https://tayga.example.test"
			f.s.cfg.Server.SecretsKey = "only-test-connection"
			f.s.cfg.CalendarOAuth = map[string]config.CalendarOAuthProvider{
				"Team": {Kind: kind, ClientID: "app", URL: "https://team.example.test", AuthorizeURL: "https://login.example.test/auth", TokenURL: "https://login.example.test/token", Scopes: []string{"calendar"}},
			}
			f.s.calendarHTTPClient = func() *http.Client {
				return &http.Client{Transport: subscriptionRoundTrip(func(r *http.Request) (*http.Response, error) {
					w := httptest.NewRecorder()
					if r.URL.Host == "login.example.test" && r.URL.Path == "/token" && r.Method == "POST" {
						w.Header().Set("Content-Type", "application/json")
						io.WriteString(w, `{"access_token":"private-original","refresh_token":"private-renew","token_type":"Bearer","expires_in":3600}`)
						return w.Result(), nil
					}
					if r.URL.Host != "team.example.test" || r.Header.Get("Authorization") != "Bearer private-original" {
						t.Fatal("unexpected calendar host or authorization")
					}
					w.Header().Set("Content-Type", "application/xml")
					if kind == "exchange" {
						if r.URL.Path != "/EWS/Exchange.asmx" || !strings.Contains(r.Header.Get("SOAPAction"), "FindItem") {
							t.Fatal("wrong Exchange request")
						}
						io.WriteString(w, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" xmlns:m="m" xmlns:t="t"><s:Body><m:FindItemResponse><m:ResponseMessages><m:FindItemResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode><m:RootFolder IncludesLastItemInRange="true"><t:Items><t:CalendarItem><t:ItemId Id="private-item" ChangeKey="private-change"/><t:UID>personal-meeting</t:UID><t:IsMeeting>true</t:IsMeeting><t:Subject>Встреча</t:Subject><t:Start>2026-12-23T09:00:00Z</t:Start><t:End>2026-12-23T10:00:00Z</t:End></t:CalendarItem></t:Items></m:RootFolder></m:FindItemResponseMessage></m:ResponseMessages></m:FindItemResponse></s:Body></s:Envelope>`)
					} else {
						if r.Method != "REPORT" || r.URL.Path != "/" {
							t.Fatal("wrong CalDAV request")
						}
						w.WriteHeader(207)
						io.WriteString(w, `<d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:response><d:href>/event.ics</d:href><d:propstat><d:prop><d:getetag>"private-event"</d:getetag><c:calendar-data>BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//Test
BEGIN:VEVENT
UID:personal-meeting
SUMMARY:Встреча
DTSTAMP:20261221T090000Z
DTSTART:20261223T090000Z
DTEND:20261223T100000Z
ATTENDEE:mailto:meeting@example.test
END:VEVENT
END:VCALENDAR
</c:calendar-data></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`)
					}
					return w.Result(), nil
				})}
			}
			start := f.call(0, "POST", calendarOAuthPath+"start", `{"provider":"Team"}`, 200)
			var a struct{ Flow string }
			if json.Unmarshal(start.Body.Bytes(), &a) != nil {
				t.Fatal("start")
			}
			cookie := start.Result().Cookies()[0]
			f.call(-1, "GET", calendarOAuthPath+"callback?code=local-code&state="+a.Flow, "", 200, "Cookie", cookie.Name+"="+cookie.Value)
			body := fmt.Sprintf(`{"flow":"%s","kind":"%s","provider":"Team","auth":"oauth2","url":"https://unrelated.invalid/","display_name":"Team","writable":true}`, a.Flow, kind)
			f.call(0, "POST", subPath, body, 201)
			subs, err := f.s.subscriptionSources(t.Context(), f.users[0])
			if err != nil || len(subs) != 1 || len(subs[0].Events) != 1 {
				t.Fatal("missing meeting")
			}
			ev := subs[0].Events[0]
			if ev["etag"] != "" {
				t.Fatal("meeting has write validator")
			}
			f.call(0, "DELETE", subPath+"/"+subs[0].ID+"/events/"+ev["id"].(string), "", 412, "If-Match", `"anything"`)
		})
	}
}
