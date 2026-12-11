package httpapi

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/tayga/tms/internal/calutil"
)

func readIMIPCalendar(t *testing.T, raw []byte) string {
	t.Helper()
	message, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	kind, params, err := mime.ParseMediaType(message.Header.Get("Content-Type"))
	if err != nil || !strings.HasPrefix(kind, "multipart/") {
		t.Fatalf("invalid invitation content type %q: %v", kind, err)
	}
	parts := multipart.NewReader(message.Body, params["boundary"])
	for {
		part, err := parts.NextPart()
		if err == io.EOF {
			t.Fatal("missing calendar part")
		}
		if err != nil {
			t.Fatal(err)
		}
		kind, _, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
		if kind == "text/calendar" {
			data, err := io.ReadAll(part)
			if err != nil {
				t.Fatal(err)
			}
			return string(data)
		}
	}
}

func TestBuildIMIPMIMEContainsMethodRequest(t *testing.T) {
	start := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	ics, err := calutil.BuildRequestICS(calutil.Event{
		UID: "uid-1", Summary: "Demo", Start: &start, End: &end,
		Organizer: calutil.Attendee{Email: "org@ex.com"},
		Attendees: []calutil.Attendee{{Email: "a@ex.com", PartStat: "NEEDS-ACTION"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw := string(buildIMIPMIME("org@ex.com", "Org", []string{"a@ex.com"}, "Invitation: Demo", "Please join", ics, "REQUEST"))
	if !strings.Contains(raw, "Content-Type: text/calendar") {
		t.Fatalf("missing calendar part:\n%s", raw)
	}
	if !strings.Contains(raw, "method=REQUEST") {
		t.Fatalf("missing method=REQUEST:\n%s", raw)
	}
	if !strings.Contains(raw, "METHOD:REQUEST") {
		t.Fatalf("missing METHOD:REQUEST body:\n%s", raw)
	}
}

func TestCancellationKeepsUIDAndSequence(t *testing.T) {
	ics, err := calutil.BuildCancelICS(calutil.Event{UID: "meeting-1", Summary: "Cancelled meeting", Sequence: 3, Organizer: calutil.Attendee{Email: "organizer@example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := calutil.ParseICS(ics)
	if err != nil || parsed.Method != "CANCEL" || parsed.Status != "CANCELLED" || parsed.Sequence != 3 || parsed.UID != "meeting-1" {
		t.Fatalf("cancel: %+v %v", parsed, err)
	}
	raw := string(buildIMIPMIME("organizer@example.com", "Organizer", []string{"attendee@example.com"}, "Cancelled", "Cancelled", ics, "CANCEL"))
	if !strings.Contains(raw, "method=CANCEL") {
		t.Fatal("missing MIME cancellation method")
	}
}
