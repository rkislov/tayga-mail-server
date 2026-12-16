// SPDX-License-Identifier: Apache-2.0
package outlookchat

import "testing"

func TestOrigin(t *testing.T) {
	for _, origin := range []string{"https://mail.example.com", "https://mail.example.com:8443", "https://[2001:db8::1]:443", "https://xn--e1afmkfd.xn--p1ai"} {
		for _, public := range []string{origin, origin + "/"} {
			if got := Origin(public); got != origin {
				t.Errorf("Origin(%q) = %q, want %q", public, got, origin)
			}
		}
	}
	for _, public := range []string{
		"", "/relative", "//mail.example.com", "http://mail.example.com", "javascript:alert(1)", "https://", "https://:443",
		"https://user:pass@mail.example.com", "https://mail.example.com@evil.example", "https://mail.example.com/anything",
		"https://mail.example.com//", "https://mail.example.com?key=value", "https://mail.example.com?", "https://mail.example.com/#",
		"https://mail.example.com/%2f", "https://mail.example.com\\evil.example", "https://mail.example.com\r\nX-Test: bad",
		"https://%65xample.com", "https://mail.example.com:", "https://mail.example.com:0", "https://mail.example.com:70000",
		"https://[invalid]", "https://mail..example.com", "https://-mail.example.com", "https://mail.example.com;evil",
	} {
		if got := Origin(public); got != "" {
			t.Errorf("unsafe Origin(%q) = %q", public, got)
		}
	}
}
