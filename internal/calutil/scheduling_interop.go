// SPDX-License-Identifier: Apache-2.0
package calutil

import (
	"fmt"
	"io"
	"maps"
	"net/mail"
	"slices"
	"strings"

	"github.com/emersion/go-ical"
)

// FlowSync and iCalendar must agree on the CLDR mapping, especially for
// repeated meetings where a fixed offset would drift across a DST change.
func IANAZoneID(id string) string {
	if zone := windowsZones[id]; zone != "" {
		return zone
	}
	return id
}

func WindowsZoneID(id string) string {
	if zone := ianaWindowsZones[id]; zone != "" {
		return zone
	}
	return id
}

func WindowsZoneLocations() []string {
	return slices.Sorted(maps.Values(windowsZones))
}

// NormalizeSchedulingCalendar operates on the decoded properties, never on
// free text. Update the VTIMEZONE definition and all references together.
func NormalizeSchedulingCalendar(cal *ical.Calendar) (bool, error) {
	changed := false
	for _, c := range cal.Children {
		switch c.Name {
		case "VTIMEZONE":
			if p := c.Props.Get("TZID"); p != nil {
				if zone := IANAZoneID(p.Value); zone != p.Value {
					p.Value = zone
					changed = true
				}
			}
		case "VEVENT":
			for _, name := range []string{"DTSTART", "DTEND", "RECURRENCE-ID", "RDATE", "EXDATE"} {
				for _, p := range c.Props.Values(name) {
					id := p.Params.Get("TZID")
					if zone := IANAZoneID(id); zone != id {
						p.Params.Set("TZID", zone)
						changed = true
					}
				}
			}
			// Some CalDAV clients use a principal UUID and supply the
			// scheduling mailbox as EMAIL. Do not infer identity from CN.
			for _, name := range []string{"ORGANIZER", "ATTENDEE"} {
				for i, p := range c.Props[name] {
					email := p.Params.Get("EMAIL")
					if email == "" {
						continue
					}
					addr, err := mail.ParseAddress(email)
					if err != nil || addr.Address != email || len(p.Params["EMAIL"]) != 1 {
						return false, fmt.Errorf("invalid scheduling email")
					}
					switch {
					case strings.HasPrefix(strings.ToLower(p.Value), "urn:uuid:"):
						c.Props[name][i].Value = "mailto:" + email
						changed = true
					case strings.HasPrefix(strings.ToLower(p.Value), "mailto:") && !strings.EqualFold(p.Value, "mailto:"+email):
						return false, fmt.Errorf("conflicting scheduling addresses")
					}
				}
			}
		}
	}
	return changed, nil
}

// decodeSchedulingICS requires one structured VCALENDAR. A truncated or
// ambiguous mail part must not turn into a meeting via the text fallback.
func decodeSchedulingICS(data string) (*ical.Calendar, error) {
	dec := ical.NewDecoder(strings.NewReader(strings.TrimSpace(strings.TrimPrefix(data, "\uFEFF")) + "\r\n"))
	cal, err := dec.Decode()
	if err != nil {
		return nil, err
	}
	if _, err = dec.Decode(); err != io.EOF {
		return nil, fmt.Errorf("unexpected data after calendar")
	}
	if _, err = NormalizeSchedulingCalendar(cal); err != nil {
		return nil, err
	}
	return cal, nil
}

// ParseSchedulingPart gives mobile clients the same normalized source and
// times as delivery, without changing the original MIME attachment.
func ParseSchedulingPart(data string) (string, ParseResult, error) {
	cal, err := decodeSchedulingICS(data)
	if err != nil {
		return "", ParseResult{}, err
	}
	wire, err := encode(cal)
	if err != nil {
		return "", ParseResult{}, err
	}
	return wire, parseDecodedICS(cal, wire), nil
}

// IsSchedulingPart recognizes inline invitations and named calendar attachments.
// A matching media type is only a candidate, not evidence of an invitation.
func IsSchedulingPart(media, filename string) bool {
	switch strings.ToLower(media) {
	case "text/calendar", "text/ics", "application/ics", "application/icalendar", "application/x-ical", "application/x-icalendar", "text/x-vcalendar":
		return true
	case "application/octet-stream", "text/plain", "":
		return strings.HasSuffix(strings.ToLower(strings.TrimSpace(filename)), ".ics")
	}
	return false
}
