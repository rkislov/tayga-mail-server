// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tayga/tms/internal/calutil"
	"github.com/tayga/tms/internal/dav"
	"github.com/tayga/tms/internal/flowsync"
	"github.com/tayga/tms/internal/storage"
)

const subPath = "/api/v1/calendar/subscriptions"

func calendarTestServer(t *testing.T, handler http.HandlerFunc) (*fileFixture, string) {
	t.Helper()
	local := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		if !ok || user != "cal-user" || password != "test-calendar-password" {
			t.Error("wrong credentials")
			w.WriteHeader(401)
			return
		}
		handler(w, r)
	}))
	t.Cleanup(local.Close)
	f := newFileFixture(t)
	f.s.cfg.Server.SecretsKey = "test-only-calendar-connection"
	// Inject a test client that trusts just the temporary TLS server. The
	// production client keeps its DNS restrictions, including loopback.
	f.s.calendarHTTPClient = func() *http.Client {
		c := subscriptionClient()
		c.Transport = limitedCalendarTransport{local.Client().Transport.(*http.Transport).Clone()}
		return c
	}
	return f, local.URL
}
func remotePayload(kind, url, collection string) string {
	b, _ := json.Marshal(map[string]string{"kind": kind, "url": url, "username": "cal-user", "password": "test-calendar-password", "collection": collection, "display_name": "Work"})
	return string(b)
}

func remoteCreate(t *testing.T, f *fileFixture, kind, url, collection string) string {
	t.Helper()
	w := f.call(0, "POST", subPath, remotePayload(kind, url, collection), 201)
	var response struct{ ID string }
	if json.Unmarshal(w.Body.Bytes(), &response) != nil || response.ID == "" {
		t.Fatal("missing id")
	}
	raw, ok, err := f.s.store.GetSetting(t.Context(), subscriptionPrefix+response.ID)
	if !ok || err != nil || strings.Contains(raw, "test-calendar-password") || strings.Contains(raw, url) || strings.Contains(raw, "cal-user") {
		t.Fatal("unencrypted source")
	}
	f.call(1, "POST", subPath+"?action=refresh&id="+response.ID, "", 404)
	return response.ID
}
func remoteSnapshot(t *testing.T, f *fileFixture) calendarSubscription {
	t.Helper()
	w := f.call(0, "GET", subPath, "", 200)
	var list struct{ Calendars []calendarSubscription }
	if json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list.Calendars) != 1 || list.Calendars[0].Secret != "" || !strings.Contains(w.Body.String(), `"writable":false`) || strings.Contains(w.Body.String(), "test-calendar-password") {
		t.Fatal("invalid subscription")
	}
	return list.Calendars[0]
}
func TestRemoteExchangeCalendar(t *testing.T) {
	var calls, mode atomic.Int32
	f, u := calendarTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.URL.Path != "/EWS/Exchange.asmx" || xml.Unmarshal(raw, new(struct{})) != nil {
			t.Error("invalid SOAP request")
		}
		action := "FindItem"
		root := `<m:RootFolder IncludesLastItemInRange="true">`
		if bytes.Contains(raw, []byte("<m:FindFolder ")) {
			action = "FindFolder"
			root += `<t:Folders><t:CalendarFolder><t:FolderId Id="A&amp;B"/><t:DisplayName>Работа</t:DisplayName></t:CalendarFolder></t:Folders>`
		} else {
			if !bytes.Contains(raw, []byte(`<t:FolderId Id="A&amp;B"/>`)) || !bytes.Contains(raw, []byte("CalendarView")) {
				t.Error("wrong folder/view")
			}
			n := calls.Add(1)
			if mode.Load() == 2 && n%3 == 2 {
				http.Error(w, "test-calendar-password", 500)
				return
			}
			if n == 1 {
				root = `<m:RootFolder IncludesLastItemInRange="false"><t:Items/>`
			} else {
				root += "<t:Items>"
				for i, typ := range []string{"Occurrence", "Exception", "Single"} {
					hour := 10
					if i == 1 && mode.Load() == 1 {
						hour = 11
					}
					root += fmt.Sprintf(`<t:CalendarItem><t:ItemId Id="occ-%d"/><t:Subject>Тест &amp; ВКС</t:Subject><t:UID>series</t:UID><t:CalendarItemType>%s</t:CalendarItemType><t:OriginalStart>2026-12-2%dT10:00:00Z</t:OriginalStart><t:Start>2026-12-2%dT%d:00:00Z</t:Start><t:End>2026-12-2%dT12:00:00Z</t:End><t:IsCancelled>%t</t:IsCancelled></t:CalendarItem>`, i, typ, i, i, hour, i, i == 2)
				}
				root += "</t:Items>"
			}
		}
		if r.Header.Get("SOAPAction") != `"`+ewsAction+action+`"` {
			t.Error("incorrect action")
		}
		w.Header().Set("Content-Type", "text/xml")
		fmt.Fprintf(w, `<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages" xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types"><s:Body><m:%[1]sResponse><m:ResponseMessages><m:%[1]sResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode>%[2]s</m:RootFolder></m:%[1]sResponseMessage></m:ResponseMessages></m:%[1]sResponse></s:Body></s:Envelope>`, action, root)
	})
	f.call(-1, "POST", subPath+"?action=discover", "", 401)
	discovery := f.call(0, "POST", subPath+"?action=discover", remotePayload("exchange", u, ""), 200)
	if !strings.Contains(discovery.Body.String(), "Работа") || discovery.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(discovery.Body.String())
	}
	id := remoteCreate(t, f, "exchange", u, "A&B")
	first := remoteSnapshot(t, f)
	if calls.Load() != 5 || len(first.Events) != 2 || first.Events[0]["summary"] != "Тест & ВКС" {
		t.Fatal(calls.Load(), first.Events)
	}
	mode.Store(1)
	f.call(0, "POST", subPath+"?action=refresh&id="+id, "", 204)
	moved := remoteSnapshot(t, f)
	if len(moved.Events) != 2 || moved.Events[1]["id"] != first.Events[1]["id"] || moved.Events[1]["start"] != "2026-12-21T11:00:00Z" {
		t.Fatal(moved.Events)
	}
	mode.Store(2)
	f.call(0, "POST", subPath+"?action=refresh&id="+id, "", 502)
	saved := remoteSnapshot(t, f)
	if saved.Error == "" || len(saved.Events) != 2 || !saved.Updated.Equal(moved.Updated) || saved.Events[1]["start"] != moved.Events[1]["start"] {
		t.Fatal("last complete view lost")
	}
	f.call(0, "DELETE", subPath+"?id="+id, "", 204)
	f.call(0, "POST", subPath+"?action=refresh&id="+id, "", 404)
}
func TestRemoteCalDAVCalendar(t *testing.T) {
	var empty atomic.Bool
	f, u := calendarTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(207)
		fmt.Fprint(w, `<d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav">`)
		defer fmt.Fprint(w, "</d:multistatus>")
		prop := func(href, property string) {
			fmt.Fprintf(w, `<d:response><d:href>%s</d:href><d:propstat><d:prop>%s</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`, href, property)
		}
		switch r.Method + " " + r.URL.Path {
		case "PROPFIND /dav/":
			prop(r.URL.Path, `<d:current-user-principal><d:href>/people/alice/</d:href></d:current-user-principal>`)
		case "PROPFIND /people/alice/":
			prop(r.URL.Path, `<c:calendar-home-set><d:href>/home/</d:href></c:calendar-home-set>`)
		case "PROPFIND /home/":
			if r.Header.Get("Depth") != "1" {
				t.Error("expected Depth 1")
			}
			for _, kind := range []string{"VEVENT", "VTODO"} {
				prop("/home/"+kind+"/", `<d:resourcetype><d:collection/><c:calendar/></d:resourcetype><d:displayname>`+kind+`</d:displayname><c:supported-calendar-component-set><c:comp name="`+kind+`"/></c:supported-calendar-component-set>`)
			}
		case "REPORT /home/VEVENT/":
			if !empty.Load() {
				prop("/home/VEVENT/1.ics", `<c:calendar-data>BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//Test//CalDAV//EN
BEGIN:VEVENT
DTSTAMP:20261001T010000Z
UID:from-dav
SUMMARY:Встреча
DTSTART;TZID=Russian Standard Time:20261225T090000
DTEND;TZID=Russian Standard Time:20261225T100000
END:VEVENT
END:VCALENDAR
</c:calendar-data>`)
			}
		default:
			t.Errorf("unexpected DAV request %s %s", r.Method, r.URL.Path)
		}
	})
	discovery := f.call(0, "POST", subPath+"?action=discover", remotePayload("caldav", u+"/dav/", ""), 200)
	if !strings.Contains(discovery.Body.String(), "/home/VEVENT/") || strings.Contains(discovery.Body.String(), "VTODO") {
		t.Fatal(discovery.Body.String())
	}
	id := remoteCreate(t, f, "caldav", u+"/dav/", "/home/VEVENT/")
	saved := remoteSnapshot(t, f)
	if len(saved.Events) != 1 || saved.Events[0]["start"] != "2026-12-25T06:00:00Z" {
		t.Fatal(saved.Events)
	}
	empty.Store(true)
	f.call(0, "POST", subPath+"?action=refresh&id="+id, "", 204)
	if len(remoteSnapshot(t, f).Events) != 0 {
		t.Fatal("remote deletion not reflected")
	}
}
func TestRemoteCalendarValidation(t *testing.T) {
	for _, src := range []calendarSource{
		{Kind: "exchange", URL: "https://mail.example.org/"},
		{Kind: "caldav", URL: "https://mail.example.org/", Collection: "//different.example.org/"},
		{Kind: "caldav", URL: "https://mail.example.org/", Collection: "/dav/../admin"},
		{Kind: "caldav", URL: "https://mail.example.org/", Auth: "ntlm"},
	} {
		if validateCalendarSource(&src) == nil {
			t.Fatal("invalid connection accepted")
		}
	}
	item := exchangeItem{ItemID: exchangeID{ID: "one"}, Start: "2026-12-23T21:00:00Z", End: "2026-12-24T21:00:00Z", IsAllDayEvent: true, StartTimeZone: exchangeID{ID: "Russian Standard Time"}}
	cal, err := item.calendar()
	if err != nil {
		t.Fatal(err)
	}
	start, err := cal.Events()[0].Props.Get("DTSTART").DateTime(time.UTC)
	if err != nil || start.Day() != 24 {
		t.Fatal(start, err)
	}
}

// Exercise the complete client against a separate instance of both protocol
// handlers with its own calendar, credentials, and database.
func TestRemoteCalendarTaygaPeer(t *testing.T) {
	ctx := t.Context()
	peer := newFileFixture(t)
	st := peer.s.store
	if err := st.EnsureDAVDefaults(ctx, peer.users[0]); err != nil {
		t.Fatal(err)
	}
	cal, err := st.GetCalendarByName(ctx, peer.users[0], "default")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Truncate(time.Hour)
	end := start.Add(time.Hour)
	data, err := calutil.BuildSimpleVEVENT(calutil.Event{UID: "peer.local", Summary: "Планёрка", Start: &start, End: &end})
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.UpsertCalendarObject(ctx, &storage.CalendarObject{CalendarID: cal.ID, UID: "peer.local", HrefName: "event.ics", Data: data, Component: "VEVENT", DTStart: &start, DTEnd: &end})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	peer.s.cfg.FlowSync.Enabled = true
	dav.Mount(mux, st, peer.s.authn)
	flowsync.Mount(mux, peer.s.cfg, peer.s.log, st, peer.s.authn, peer.s.ms)
	local := httptest.NewTLSServer(mux)
	defer local.Close()
	f := newFileFixture(t)
	f.s.calendarHTTPClient = func() *http.Client {
		c := subscriptionClient()
		c.Transport = limitedCalendarTransport{local.Client().Transport.(*http.Transport).Clone()}
		return c
	}
	for _, kind := range []string{"exchange", "caldav"} {
		t.Run(kind, func(t *testing.T) {
			src := calendarSource{URL: local.URL, Kind: kind, Username: "owner@example.com", Password: "test-secret"}
			if kind == "caldav" {
				src.URL += "/dav/cal/"
			}
			if err := validateCalendarSource(&src); err != nil {
				t.Fatal(err)
			}
			calendars, err := f.s.discoverCalendars(ctx, src)
			if err != nil || len(calendars) == 0 {
				t.Fatal("discovery", calendars, err)
			}
			if kind == "caldav" {
				src.Collection = calendars[0].ID
			}
			client := f.s.newCalendarClient(src)
			defer client.CloseIdleConnections()
			objects, err := fetchSubscriptionCalendars(ctx, src, client)
			if err != nil {
				t.Fatal(err)
			}
			events, err := subscriptionEvents("remote-tayga", objects)
			if err != nil || len(events) != 1 || events[0]["summary"] != "Планёрка" || events[0]["start"] != start.Format(time.RFC3339) {
				t.Fatal(events, err)
			}
			if kind == "caldav" {
				f.s.cfg.Server.SecretsKey = "only-test-peer"
				sub := calendarSubscription{ID: "external-" + storage.NewID(), UserID: f.users[0], Kind: kind, Writable: true}
				if err := f.s.sealConnection(&sub, calendarConnection{calendarSource: src}); err != nil {
					t.Fatal(err)
				}
				f.s.syncSubscription(ctx, &sub)
				if sub.Error != "" || f.s.saveSubscription(ctx, sub) != nil {
					t.Fatal("sync", sub.Error)
				}
				target, version := remoteVersion(t, f, sub.ID)
				f.call(0, "PUT", target, sampleChange, 200, "If-Match", version)
				if !strings.Contains(f.call(0, "GET", subPath, "", 200).Body.String(), `Тест \u0026 зал`) {
					t.Fatal("missing updated event")
				}
				target, next := remoteVersion(t, f, sub.ID)
				if version == next {
					t.Fatal("unchanged ETag")
				}
				f.call(0, "DELETE", target, "", 200, "If-Match", next)
				f.call(0, "POST", subPath+"/"+sub.ID+"/events", sampleChange, 200)
				remoteVersion(t, f, sub.ID)
			}
		})
	}
}

func TestRemoteCalendarDisconnectDuringRefresh(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{}, 1)
	var calls atomic.Int32
	f, url := calendarTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 2 {
			close(started)
			select {
			case <-finish:
			case <-r.Context().Done():
				return
			}
		}
		fmt.Fprint(w, "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Test//EN\r\nEND:VCALENDAR\r\n")
	})
	id := remoteCreate(t, f, "ical", url, "")
	defer close(finish)
	ctx := t.Context()
	subs, err := f.s.subscriptionSources(ctx, f.users[0])
	if err != nil || len(subs) != 1 {
		t.Fatal(err)
	}
	result := make(chan bool, 1)
	go func() {
		saved, err := f.s.refreshSubscription(ctx, &subs[0])
		result <- saved || err != nil
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("request did not start")
	}
	f.call(0, "DELETE", subPath+"?id="+id, "", 204)
	finish <- struct{}{}
	if <-result {
		t.Fatal("late refresh restored disconnected calendar")
	}
	if subs, err := f.s.subscriptionSources(ctx, f.users[0]); err != nil || len(subs) != 0 {
		t.Fatal("disconnect lost", err)
	}
}
