// Package davsource supplies protocol-level DAV fixtures without external services.
package davsource

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const Event = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Fixture//EN\r\nBEGIN:VEVENT\r\nUID:event-one\r\nDTSTAMP:20261101T120000Z\r\nDTSTART:20261201T120000Z\r\nDTEND:20261201T130000Z\r\nSUMMARY:Imported event\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
const Task = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Fixture//EN\r\nBEGIN:VTODO\r\nUID:task-two\r\nDTSTAMP:20261101T120000Z\r\nSUMMARY:Imported task\r\nEND:VTODO\r\nEND:VCALENDAR\r\n"
const ContactOne = "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:contact-one\r\nFN:First contact\r\nN:Contact;First;;;\r\nEND:VCARD\r\n"
const ContactTwo = "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:contact-two\r\nFN:Second contact\r\nN:Contact;Second;;;\r\nEND:VCARD\r\n"

func New(t testing.TB, kind string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		if !ok || user != "source-user" || password != "source-secret" {
			http.Error(w, "auth required", 401)
			return
		}
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(207)
		fmt.Fprint(w, `<d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav" xmlns:a="urn:ietf:params:xml:ns:carddav">`)
		defer fmt.Fprint(w, `</d:multistatus>`)
		if r.Method == "PROPFIND" {
			href, props := r.URL.Path, `<d:current-user-principal><d:href>/principal/</d:href></d:current-user-principal><a:addressbook-home-set><d:href>/books/</d:href></a:addressbook-home-set>`
			if kind == "caldav" {
				href = "/calendar/"
				props = `<d:resourcetype><d:collection/><c:calendar/></d:resourcetype><d:displayname>Source</d:displayname>`
			} else if !strings.Contains(string(body), "current-user-principal") && !strings.Contains(string(body), "addressbook-home-set") {
				href = "/books/default/"
				props = `<d:resourcetype><d:collection/><a:addressbook/></d:resourcetype><d:displayname>Source</d:displayname>`
			}
			fmt.Fprintf(w, `<d:response><d:href>%s</d:href><d:propstat><d:prop>%s</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`, href, props)
			return
		}
		if r.Method != "REPORT" {
			return
		}
		write := func(href, tag, data string) {
			fmt.Fprintf(w, `<d:response><d:href>%s</d:href><d:propstat><d:prop><d:getetag>"fixture"</d:getetag><%s><![CDATA[%s]]></%s></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`, href, tag, data, tag)
		}
		if kind == "caldav" {
			if strings.Contains(string(body), `name="VTODO"`) {
				write("/calendar/task.ics", "c:calendar-data", Task)
			} else {
				write("/calendar/event.ics", "c:calendar-data", Event)
			}
		} else {
			write("/books/default/one.vcf", "a:address-data", ContactOne)
			write("/books/default/two.vcf", "a:address-data", ContactTwo)
		}
	}))
}
