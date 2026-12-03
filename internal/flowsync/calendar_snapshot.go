package flowsync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"io"
	"strconv"

	"github.com/tayga/tms/internal/storage"
)

func (h *easHandler) calendarSnapshotHashes(ctx context.Context, u *storage.User, id string) (map[string]string, error) {
	objects, err := h.store.ListCalendarObjects(ctx, id)
	if err != nil {
		return nil, err
	}
	hashes := make(map[string]string, len(objects))
	preferences := contextPreferences(ctx).hash()
	err = h.visitCalendarObjects(ctx, u, objects, func(a calendarAdd) error {
		hash := sha256.New()
		if err := writeCalendarSnapshotCanonical(hash, a); err != nil {
			return err
		}
		hash.Write([]byte(preferences))
		hashes[a.ServerID] = hex.EncodeToString(hash.Sum(nil))
		return nil
	})
	return hashes, err
}

// Match parseProtocolXML(renderCalendarSyncXML(...)).Add.render() exactly.
// Known scalar fields go straight to the canonical encoder; generated complex
// fragments retain the existing XML parser, namespaces and depth checks.
func calendarSnapshotCanonical(a calendarAdd) (string, error) {
	var buffer bytes.Buffer
	if err := writeCalendarSnapshotCanonical(&buffer, a); err != nil {
		return "", err
	}
	return buffer.String(), nil
}

func writeCalendarSnapshotCanonical(destination io.Writer, a calendarAdd) error {
	location, locationText, err := calendarSnapshotFragment(a.LocationXML)
	if err != nil {
		return err
	}
	tail, tailText, err := calendarSnapshotFragment(a.MeetingXML + a.AttachmentsXML)
	if err != nil {
		return err
	}
	e := xml.NewEncoder(destination)
	start := func(space, name string) xml.StartElement {
		v := xml.StartElement{Name: xml.Name{Space: space, Local: name}}
		e.EncodeToken(v)
		return v
	}
	text := func(s string) {
		if s != "" {
			e.EncodeToken(xml.CharData(s))
		}
	}
	field := func(space, name, value string) { v := start(space, name); text(value); e.EncodeToken(v.End()) }
	add := start("AirSync:", "Add")
	field("AirSync:", "ServerId", a.ServerID)
	app := start("AirSync:", "ApplicationData")
	text(locationText + tailText)
	field("Calendar:", "Subject", a.Subject)
	if a.LocationXML != "" {
		for _, node := range location {
			node.writeXML(e)
		}
	} else if a.Location != "" {
		field("Calendar:", "Location", a.Location)
	}
	if a.StartTime != "" {
		field("Calendar:", "StartTime", calendarWireTime(a.StartTime))
	}
	if a.EndTime != "" {
		field("Calendar:", "EndTime", calendarWireTime(a.EndTime))
	}
	field("Calendar:", "UID", a.UID)
	field("Calendar:", "AllDayEvent", strconv.Itoa(bool01(a.AllDay)))
	for _, node := range tail {
		node.writeXML(e)
	}
	body := start("AirSyncBase:", "Body")
	field("AirSyncBase:", "Type", "1")
	field("AirSyncBase:", "EstimatedDataSize", strconv.Itoa(len(a.Body)))
	field("AirSyncBase:", "Truncated", "0")
	field("AirSyncBase:", "Data", a.Body)
	e.EncodeToken(body.End())
	e.EncodeToken(app.End())
	e.EncodeToken(add.End())
	if err = e.Flush(); err != nil {
		return err
	}
	return nil
}

func calendarSnapshotFragment(fragment string) ([]*protocolNode, string, error) {
	if fragment == "" {
		return nil, "", nil
	}
	// Retain the same namespace context and nesting budget as the full Sync.
	doc, err := parseProtocolXML([]byte(`<Sync xmlns="AirSync:"><Collections><Collection><Commands><Add><ApplicationData>` + fragment + `</ApplicationData></Add></Commands></Collection></Collections></Sync>`))
	if err != nil {
		return nil, "", err
	}
	app := doc.find("ApplicationData")
	return app.Children, app.Text, nil
}
