// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/emersion/go-webdav"
	"github.com/emersion/go-webdav/caldav"
)

type remoteCalendar struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Use a fresh transport per account. NTLM authenticates the connection,
// so pooling connections across users would mix their identities.
func (s *Server) newCalendarClient(src calendarSource) *http.Client {
	if s.calendarHTTPClient != nil {
		return s.calendarHTTPClient()
	}
	client := subscriptionClient()
	if src.Auth == "ntlm" {
		proto := new(http.Protocols)
		proto.SetHTTP1(true)
		client.Transport.(limitedCalendarTransport).base.Protocols = proto
	}
	return client
}

func (s *Server) discoverCalendars(ctx context.Context, src calendarSource) ([]remoteCalendar, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	client := s.newCalendarClient(src)
	defer client.CloseIdleConnections()
	if src.Kind == "graph" {
		return graphCalendars(ctx, src, client)
	}
	if src.Kind == "exchange" {
		return (&exchangeReader{src: src, client: client}).calendars(ctx)
	}
	if src.Kind != "caldav" {
		return nil, errors.New("choose CalDAV or Exchange for discovery")
	}
	u, _ := url.Parse(src.URL)
	cli, err := caldav.NewClient(&calendarDAVClient{client: client, src: src, base: u}, src.URL)
	if err != nil {
		return nil, errors.New("invalid CalDAV endpoint")
	}
	// Both a DAV service root and a user's calendar home are valid entry points.
	home := u.Path
	if home == "" {
		home = "/"
	}
	if principal, err := cli.FindCurrentUserPrincipal(ctx); err == nil && validDAVPath(principal) {
		if found, err := cli.FindCalendarHomeSet(ctx, principal); err == nil && validDAVPath(found) {
			home = found
		}
	}
	folders, err := cli.FindCalendars(ctx, home)
	if err != nil {
		return nil, errors.New("CalDAV discovery failed, check the DAV address or use a calendar collection URL")
	}
	out := []remoteCalendar{}
	for _, f := range folders {
		if !validDAVPath(f.Path) || len(out) >= 1000 {
			return nil, errors.New("invalid CalDAV collection list")
		}
		events := len(f.SupportedComponentSet) == 0
		for _, c := range f.SupportedComponentSet {
			events = events || strings.EqualFold(c, "VEVENT")
		}
		if events {
			out = append(out, remoteCalendar{ID: f.Path, Name: f.Name})
		}
	}
	return out, nil
}

func validDAVPath(p string) bool {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || len(p) > 4096 || strings.ContainsAny(p, "\r\n\x00\\") {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

type calendarDAVClient struct {
	client *http.Client
	src    calendarSource
	base   *url.URL
}

func (c *calendarDAVClient) Do(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" || req.URL.Host != c.base.Host || req.URL.User != nil || !validDAVPath(req.URL.Path) {
		return nil, errors.New("unexpected CalDAV destination")
	}
	// go-webdav joins the endpoint and an empty path for principal discovery.
	// Preserve a trailing slash so DAV servers need not issue a redirect.
	if req.Method == "PROPFIND" && req.URL.Path+"/" == c.base.Path {
		req.URL.Path = c.base.Path
	}
	if c.src.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.src.bearer)
		return c.client.Do(req)
	}
	if c.src.Username != "" {
		return webdav.HTTPClientWithBasicAuth(c.client, c.src.Username, c.src.Password).Do(req)
	}
	return c.client.Do(req)
}
