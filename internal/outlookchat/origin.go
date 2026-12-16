// SPDX-License-Identifier: Apache-2.0
package outlookchat

import (
	"net"
	"net/url"
	"strconv"
	"strings"
)

// Origin accepts the configured HTTPS server origin, optionally followed by
// a single slash. Never derive Office URLs from a request Host or contact.
func Origin(publicURL string) string {
	base, err := url.Parse(publicURL)
	if err != nil || base.Scheme != "https" || base.User != nil ||
		(base.EscapedPath() != "" && base.EscapedPath() != "/") ||
		strings.ContainsAny(publicURL, "?#\\%") || strings.HasSuffix(base.Host, ":") {
		return ""
	}
	host := base.Hostname()
	if host == "" {
		return ""
	}
	if strings.HasPrefix(base.Host, "[") {
		if !strings.Contains(host, ":") || net.ParseIP(host) == nil {
			return ""
		}
	} else {
		// Reject ambiguous authorities and punctuation that browsers may
		// normalize differently. Internationalized names use ASCII IDNA form.
		if len(host) > 253 {
			return ""
		}
		for _, label := range strings.Split(host, ".") {
			if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return ""
			}
			for _, c := range label {
				if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
					return ""
				}
			}
		}
	}
	if port := base.Port(); port != "" {
		if n, e := strconv.ParseUint(port, 10, 16); e != nil || n == 0 {
			return ""
		}
	}
	return "https://" + base.Host
}
