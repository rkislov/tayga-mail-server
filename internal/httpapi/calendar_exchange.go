// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Azure/go-ntlmssp"
	"github.com/emersion/go-ical"
	"github.com/tayga/tms/internal/calutil"
)

// Keep the SOAP surface read-only. Only the server-issued folder identifier
// is carried from discovery into FindItem, never an arbitrary SOAP fragment.
const ewsEnvelope = `<?xml version="1.0" encoding="utf-8"?>
<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"
 xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types"
 xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages">
<s:Header><t:RequestServerVersion Version="Exchange2010_SP2"/>
<t:TimeZoneContext><t:TimeZoneDefinition Id="UTC"/></t:TimeZoneContext></s:Header>
<s:Body>`
const ewsAction = "http://schemas.microsoft.com/exchange/services/2006/messages/"

type exchangeID struct {
	ID string `xml:"Id,attr"`
}
type exchangeFolder struct {
	FolderID    exchangeID `xml:"FolderId"`
	DisplayName string
}
type exchangeItem struct {
	ItemID                                   exchangeID `xml:"ItemId"`
	UID, Subject, Location, CalendarItemType string
	Start, End, OriginalStart                string
	IsAllDayEvent, IsCancelled               bool
	StartTimeZone                            exchangeID
}
type exchangeRoot struct {
	Complete *bool            `xml:"IncludesLastItemInRange,attr"`
	Total    int              `xml:"TotalItemsInView,attr"`
	Offset   int              `xml:"IndexedPagingOffset,attr"`
	Folders  []exchangeFolder `xml:"Folders>CalendarFolder"`
	Items    []exchangeItem   `xml:"Items>CalendarItem"`
}
type exchangeMessage struct {
	Class        string `xml:"ResponseClass,attr"`
	ResponseCode string
	Root         *exchangeRoot `xml:"RootFolder"`
}
type exchangeEnvelope struct {
	XMLName xml.Name          `xml:"http://schemas.xmlsoap.org/soap/envelope/ Envelope"`
	Folders []exchangeMessage `xml:"Body>FindFolderResponse>ResponseMessages>FindFolderResponseMessage"`
	Items   []exchangeMessage `xml:"Body>FindItemResponse>ResponseMessages>FindItemResponseMessage"`
}

type exchangeReader struct {
	src                calendarSource
	client             *http.Client
	requests, received int
}

var errExchangeRange = errors.New("Exchange calendar range exceeds server limit")
var errExchangeResponse = errors.New("invalid or incomplete Exchange calendar response")

func (x *exchangeReader) query(ctx context.Context, action, body string) (*exchangeRoot, error) {
	x.requests++
	if x.requests > 64 {
		return nil, errExchangeRange
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, x.src.URL, strings.NewReader(ewsEnvelope+body+"</s:Body></s:Envelope>"))
	if err != nil {
		return nil, errExchangeResponse
	}
	req.Header.Set("Content-Type", "text/xml; charset=utf-8")
	req.Header.Set("SOAPAction", `"`+ewsAction+action+`"`)
	req.SetBasicAuth(x.src.Username, x.src.Password)
	client := x.client
	if x.src.Auth == "ntlm" {
		copy := *client
		copy.Transport = ntlmssp.Negotiator{RoundTripper: client.Transport}
		client = &copy
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("cannot connect to Exchange EWS, check HTTPS endpoint")
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return nil, errors.New("Exchange rejected access, check login and authentication method")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Exchange HTTP status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(subscriptionLimit-x.received)+1))
	x.received += len(data)
	if err != nil || x.received > subscriptionLimit {
		return nil, errors.New("Exchange response incomplete or exceeds 20 MiB")
	}
	var envelope exchangeEnvelope
	if xml.Unmarshal(data, &envelope) != nil {
		return nil, errExchangeResponse
	}
	messages := envelope.Items
	if action == "FindFolder" {
		messages = envelope.Folders
	}
	if len(messages) != 1 {
		return nil, errExchangeResponse
	}
	msg := messages[0]
	if msg.ResponseCode == "ErrorCalendarViewRangeTooBig" || msg.ResponseCode == "ErrorExceededFindCountLimit" {
		return nil, errExchangeRange
	}
	if msg.Class != "Success" || msg.ResponseCode != "NoError" || msg.Root == nil {
		return nil, errors.New("Exchange declined the calendar request, check folder and access")
	}
	return msg.Root, nil
}

func (x *exchangeReader) calendars(ctx context.Context) ([]remoteCalendar, error) {
	var out []remoteCalendar
	for offset := 0; ; {
		root, err := x.query(ctx, "FindFolder", fmt.Sprintf(`<m:FindFolder Traversal="Deep">
<m:FolderShape><t:BaseShape>Default</t:BaseShape></m:FolderShape>
<m:IndexedPageFolderView MaxEntriesReturned="250" Offset="%d" BasePoint="Beginning"/>
<m:Restriction><t:IsEqualTo><t:FieldURI FieldURI="folder:FolderClass"/><t:FieldURIOrConstant><t:Constant Value="IPF.Appointment"/></t:FieldURIOrConstant></t:IsEqualTo></m:Restriction>
<m:ParentFolderIds><t:DistinguishedFolderId Id="msgfolderroot"/></m:ParentFolderIds></m:FindFolder>`, offset))
		if err != nil {
			return nil, err
		}
		for _, f := range root.Folders {
			if f.FolderID.ID == "" || len(f.FolderID.ID) > 4096 || len(out) >= 1000 {
				return nil, errExchangeResponse
			}
			out = append(out, remoteCalendar{ID: f.FolderID.ID, Name: f.DisplayName})
		}
		if root.Complete == nil || *root.Complete {
			return out, nil
		}
		if root.Offset <= offset {
			return nil, errExchangeResponse
		}
		offset = root.Offset
	}
}

func exchangeTime(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	// The request specifies UTC even for values without a zone suffix.
	return time.Parse("2006-01-02T15:04:05", s)
}
func (item exchangeItem) calendar() (*ical.Calendar, error) {
	start, err := exchangeTime(item.Start)
	end, endErr := exchangeTime(item.End)
	if err != nil || endErr != nil || end.Before(start) || item.ItemID.ID == "" || item.CalendarItemType == "RecurringMaster" {
		return nil, errExchangeResponse
	}
	uid := item.UID
	if uid == "" {
		uid = item.ItemID.ID
	}
	cal := ical.NewCalendar()
	cal.Props.SetText("VERSION", "2.0")
	cal.Props.SetText("PRODID", calutil.ProdID)
	ev := ical.NewEvent()
	ev.Props.SetDateTime("DTSTAMP", time.Now().UTC())
	ev.Props.SetText("UID", uid)
	ev.Props.SetText("SUMMARY", item.Subject)
	ev.Props.SetText("LOCATION", item.Location)
	if item.IsAllDayEvent {
		if id := calutil.IANAZoneID(item.StartTimeZone.ID); id != "" && id != "Local" {
			if zone, e := time.LoadLocation(id); e == nil {
				start, end = start.In(zone), end.In(zone)
			}
		}
		ev.Props.SetDate("DTSTART", start)
		ev.Props.SetDate("DTEND", end)
	} else {
		ev.Props.SetDateTime("DTSTART", start.UTC())
		ev.Props.SetDateTime("DTEND", end.UTC())
	}
	// CalendarView already expands a series. Preserve distinct occurrences
	// sharing the same UID and retain identity when an exception is moved.
	if item.CalendarItemType == "Occurrence" || item.CalendarItemType == "Exception" || item.OriginalStart != "" {
		original := start
		if item.OriginalStart != "" {
			original, err = exchangeTime(item.OriginalStart)
			if err != nil {
				return nil, errExchangeResponse
			}
		}
		ev.Props.SetDateTime("RECURRENCE-ID", original.UTC())
	}
	cal.Children = append(cal.Children, ev.Component)
	return cal, nil
}

func (x *exchangeReader) events(ctx context.Context, now time.Time) ([]*ical.Calendar, error) {
	folder := `<t:DistinguishedFolderId Id="calendar"/>`
	if x.src.Collection != "" {
		var attr bytes.Buffer
		if xml.EscapeText(&attr, []byte(x.src.Collection)) != nil {
			return nil, errExchangeResponse
		}
		folder = `<t:FolderId Id="` + attr.String() + `"/>`
	}
	const shape = `<m:FindItem Traversal="Shallow"><m:ItemShape><t:BaseShape>IdOnly</t:BaseShape>
<t:AdditionalProperties><t:FieldURI FieldURI="item:Subject"/><t:FieldURI FieldURI="calendar:UID"/>
<t:FieldURI FieldURI="calendar:Start"/><t:FieldURI FieldURI="calendar:End"/>
<t:FieldURI FieldURI="calendar:Location"/><t:FieldURI FieldURI="calendar:IsAllDayEvent"/>
<t:FieldURI FieldURI="calendar:IsCancelled"/><t:FieldURI FieldURI="calendar:CalendarItemType"/>
<t:FieldURI FieldURI="calendar:OriginalStart"/><t:FieldURI FieldURI="calendar:StartTimeZone"/>
</t:AdditionalProperties></m:ItemShape>`
	var result []*ical.Calendar
	seen := map[string]bool{}
	var read func(time.Time, time.Time) error
	read = func(from, to time.Time) error {
		view := fmt.Sprintf(`<m:CalendarView StartDate="%s" EndDate="%s" MaxEntriesReturned="1000"/>`, from.Format(time.RFC3339), to.Format(time.RFC3339))
		root, err := x.query(ctx, "FindItem", shape+view+"<m:ParentFolderIds>"+folder+"</m:ParentFolderIds></m:FindItem>")
		if err != nil && !errors.Is(err, errExchangeRange) {
			return err
		}
		if err != nil || root.Complete != nil && !*root.Complete || root.Total > len(root.Items) || root.Complete == nil && len(root.Items) >= 1000 {
			if to.Sub(from) <= time.Minute {
				return errExchangeRange
			}
			mid := from.Add(to.Sub(from) / 2).Truncate(time.Second)
			if err := read(from, mid); err != nil {
				return err
			}
			return read(mid, to)
		}
		for _, item := range root.Items {
			if item.IsCancelled || seen[item.ItemID.ID] {
				continue
			}
			cal, err := item.calendar()
			if err != nil {
				return err
			}
			seen[item.ItemID.ID] = true
			result = append(result, cal)
			if len(result) > 10000 {
				return errExchangeRange
			}
		}
		return nil
	}
	today := now.UTC().Truncate(24 * time.Hour)
	for year := -1; year < 2; year++ {
		if err := read(today.AddDate(year, 0, 0), today.AddDate(year+1, 0, 0)); err != nil {
			return nil, err
		}
	}
	return result, nil
}
