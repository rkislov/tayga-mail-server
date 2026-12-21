// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/emersion/go-ical"
	"github.com/tayga/tms/internal/storage"
)

var errGraph = errors.New("Не удалось прочитать ответ Microsoft Graph")

func validGraphID(id string) bool {
	return id != "" && id != "." && id != ".." && len(id) <= 4096 && !strings.ContainsAny(id, "/\\?#%\r\n\x00")
}
func graphCalendar(src calendarSource) string {
	if src.Collection == "" {
		return graphBase + "/me/calendar"
	}
	return graphBase + "/me/calendars/" + url.PathEscape(src.Collection)
}

type graphTime struct {
	DateTime string `json:"dateTime"`
	TimeZone string `json:"timeZone"`
}
type graphObject struct {
	ID, Name, Subject, ICalUID, Type, OriginalStart string
	Tag                                             string `json:"@odata.etag"`
	IsCancelled, IsAllDay                           bool
	Start, End                                      graphTime
	Location                                        struct{ DisplayName string }
	Attendees                                       []json.RawMessage
}
type graphPage struct {
	Value []graphObject
	Next  string `json:"@odata.nextLink"`
}

func graphRequest(ctx context.Context, src calendarSource, client *http.Client, method, endpoint, tag string, body []byte) (*http.Response, error) {
	u, err := url.Parse(endpoint)
	if err != nil || src.bearer == "" || u.Scheme != "https" || u.Host != "graph.microsoft.com" || u.User != nil || u.Fragment != "" || !strings.HasPrefix(u.Path, "/v1.0/me/") || !validDAVPath(u.Path) {
		return nil, errGraph
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, errGraph
	}
	src.authorize(req)
	req.Header.Set("Prefer", `outlook.timezone="UTC", IdType="ImmutableId"`)
	if tag != "" {
		req.Header.Set("If-Match", tag)
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errGraph
	}
	if resp.StatusCode/100 != 2 {
		resp.Body.Close()
		return nil, remoteHTTPError(resp.StatusCode)
	}
	return resp, nil
}
func graphPages(ctx context.Context, src calendarSource, client *http.Client, path, query string, limit int) ([]graphObject, error) {
	endpoint := path + "?" + query
	left := int64(subscriptionLimit)
	var out []graphObject
	for n := 0; endpoint != ""; n++ {
		if n >= 64 {
			return nil, errGraph
		}
		next, err := url.Parse(endpoint)
		if err != nil || next.Scheme+"://"+next.Host+next.EscapedPath() != path {
			return nil, errGraph
		}
		resp, err := graphRequest(ctx, src, client, "GET", endpoint, "", nil)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, left+1))
		resp.Body.Close()
		left -= int64(len(data))
		var page graphPage
		if err != nil || left < 0 || json.Unmarshal(data, &page) != nil || page.Value == nil || len(out)+len(page.Value) > limit {
			return nil, errGraph
		}
		out = append(out, page.Value...)
		endpoint = page.Next
	}
	return out, nil
}
func graphCalendars(ctx context.Context, src calendarSource, client *http.Client) ([]remoteCalendar, error) {
	objects, err := graphPages(ctx, src, client, graphBase+"/me/calendars", "$select=id,name&$top=100", 1000)
	if err != nil {
		return nil, err
	}
	out := []remoteCalendar{}
	for _, o := range objects {
		if !validGraphID(o.ID) {
			return nil, errGraph
		}
		out = append(out, remoteCalendar{ID: o.ID, Name: o.Name})
	}
	return out, nil
}

func graphEvents(ctx context.Context, src calendarSource, client *http.Client, now time.Time) ([]*ical.Calendar, error) {
	q := url.Values{"startDateTime": {now.AddDate(-1, 0, 0).Format(time.RFC3339)}, "endDateTime": {now.AddDate(2, 0, 0).Format(time.RFC3339)}, "$top": {"500"},
		"$select": {"id,iCalUId,type,originalStart,subject,start,end,location,isAllDay,isCancelled,attendees,changeKey"}}
	items, err := graphPages(ctx, src, client, graphCalendar(src)+"/calendarView", q.Encode(), 10000)
	if err != nil {
		return nil, err
	}
	var out []*ical.Calendar
	for _, o := range items {
		if o.IsCancelled {
			continue
		}
		if !validGraphID(o.ID) || !strings.EqualFold(o.Start.TimeZone, "UTC") || !strings.EqualFold(o.End.TimeZone, "UTC") {
			return nil, errGraph
		}
		item := exchangeItem{ItemID: exchangeID{ID: o.ID}, UID: o.ICalUID, Subject: o.Subject, Start: o.Start.DateTime, End: o.End.DateTime, IsAllDayEvent: o.IsAllDay, Location: o.Location.DisplayName}
		ref := remoteReference{ID: o.ID, Tag: o.Tag, Locked: len(o.Attendees) > 0}
		if o.Type == "occurrence" || o.Type == "exception" {
			item.CalendarItemType = "Occurrence"
			item.OriginalStart = o.OriginalStart
			ref.Instance = o.Start.DateTime
		}
		cal, err := item.calendar()
		if err != nil {
			return nil, errGraph
		}
		if src.sources != nil {
			src.sources[cal] = ref
		}
		out = append(out, cal)
	}
	return out, nil
}
func (m *calendarChange) graph(ctx context.Context, src calendarSource, client *http.Client, ref remoteReference) error {
	path := graphCalendar(src) + "/events"
	method := m.Method
	if method != "POST" {
		if !validGraphID(ref.ID) {
			return errCalendarConflict
		}
		path += "/" + url.PathEscape(ref.ID)
		if method == "PUT" {
			method = "PATCH"
		}
	}
	var data []byte
	if method != "DELETE" {
		dt := func(t time.Time) graphTime {
			return graphTime{DateTime: t.UTC().Format("2006-01-02T15:04:05"), TimeZone: "UTC"}
		}
		payload := map[string]any{"subject": m.Summary, "location": map[string]string{"displayName": m.Location}, "start": dt(m.Start), "end": dt(m.End), "isAllDay": m.AllDay}
		if method == "POST" {
			payload["transactionId"] = storage.NewID()
		}
		if m.Description != nil {
			payload["body"] = map[string]string{"contentType": "text", "content": *m.Description}
		}
		data, _ = json.Marshal(payload)
	}
	resp, err := graphRequest(ctx, src, client, method, path, ref.Tag, data)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("Graph HTTP %d", resp.StatusCode)
	}
	return nil
}
