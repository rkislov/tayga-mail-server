package calutil

import (
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"time"
)

// IMIPMessage builds a snapshot once; retries reuse the same bytes and ID.
func IMIPMessage(from, name, to, subject, text, ics, method, id string, date time.Time) []byte {
	return IMIPMessageToMany(from, name, []string{to}, subject, text, ics, method, id, date)
}

// IMIPMessageToMany records the actual recipient set on one organizer snapshot.
func IMIPMessageToMany(from, name string, recipients []string, subject, text, ics, method, id string, date time.Time) []byte {
	clean := func(s string) string { return strings.NewReplacer("\r", "", "\n", "").Replace(s) }
	fromAddress := (&mail.Address{Name: clean(name), Address: clean(from)}).String()
	var to []string
	for _, recipient := range recipients {
		to = append(to, (&mail.Address{Address: clean(recipient)}).String())
	}
	toAddress := strings.Join(to, ", ")
	boundary := "tayga-cal-" + clean(id)
	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%s@tayga>\r\nMIME-Version: 1.0\r\n", fromAddress, toAddress, mime.QEncoding.Encode("UTF-8", clean(subject)), date.UTC().Format(time.RFC1123Z), clean(id))
	fmt.Fprintf(&b, "Content-Type: multipart/alternative; boundary=\"%s\"\r\n\r\n", boundary)
	writePart := func(contentType, disposition, body string) {
		fmt.Fprintf(&b, "--%s\r\nContent-Type: %s\r\n", boundary, contentType)
		if disposition != "" {
			fmt.Fprintf(&b, "Content-Disposition: %s\r\n", disposition)
		}
		b.WriteString("Content-Transfer-Encoding: quoted-printable\r\n\r\n")
		encoded := quotedprintable.NewWriter(&b)
		_, _ = encoded.Write([]byte(body))
		_ = encoded.Close()
		b.WriteString("\r\n")
	}
	writePart("text/plain; charset=utf-8", "", text)
	if html := renderInvitationHTML(ics, method, subject, text); html != "" {
		writePart("text/html; charset=utf-8", "", html)
	}
	writePart("text/calendar; charset=utf-8; method="+clean(method)+"; component=vevent", `inline; filename="invite.ics"`, ics)
	fmt.Fprintf(&b, "--%s--\r\n", boundary)
	return []byte(b.String())
}
