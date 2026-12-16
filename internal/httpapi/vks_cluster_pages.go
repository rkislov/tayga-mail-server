// SPDX-License-Identifier: Apache-2.0
package httpapi

import (
	"net/http"
	"net/url"
	"strings"
)

// IsClusterMeetingPage recognizes the exact UI routes used by calendar and
// chat links. The guest secret stays in the browser's URL fragment.
func IsClusterMeetingPage(u *url.URL) bool {
	if u.EscapedPath() != u.Path || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return false
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return false
	}
	switch u.Path {
	case "/":
		if len(q["app"]) != 1 || q.Get("app") != "vks" {
			return false
		}
		q.Del("app")
		if q.Has("join") {
			if len(q["join"]) != 1 || q.Get("join") != "1" || !q.Has("room") {
				return false
			}
			q.Del("join")
		}
	case "/meeting":
	default:
		return false
	}
	if len(q) == 0 {
		return true
	}
	_, valid := calendarMeetingID(q.Get("room"))
	return len(q) == 1 && len(q["room"]) == 1 && valid
}

func clusterMeetingProfile(r *http.Request) bool {
	if r.Method != http.MethodGet || r.URL.RawQuery != "" || r.URL.ForceQuery ||
		len(r.Header.Values("Referer")) != 1 || r.Header.Get("Upgrade") != "" {
		return false
	}
	ref, err := url.Parse(r.Referer())
	if err != nil || ref.Hostname() == "" || ref.Path != "/" ||
		(ref.Scheme != "https" && ref.Scheme != "http") || !IsClusterMeetingPage(ref) {
		return false
	}
	scheme, host := "http", r.Host
	if r.TLS != nil {
		scheme = "https"
		// The coordinator sees an mTLS connection from the verified
		// frontend. HTTPFrontend replaces these headers via SetXForwarded.
		if len(r.TLS.VerifiedChains) > 0 && r.Header.Get("X-Forwarded-Proto") != "" {
			scheme, host = r.Header.Get("X-Forwarded-Proto"), r.Header.Get("X-Forwarded-Host")
		}
	}
	return ref.Scheme == scheme && strings.EqualFold(ref.Host, host)
}
