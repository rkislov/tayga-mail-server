// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"strings"
	"unicode/utf16"
)

// MS-OXCMSG 2.2.3.1.2 and 3.1.5.13. Clients read the two subject fields
// from OpenMessage and ReloadCachedInformation, even for associated items.
func (a *associatedEdit) appendMessageInfo(out []byte) []byte {
	prefix, _, _ := mapiReadUnicode(a.property(0x003d001f))
	normalized, _, ok := mapiReadUnicode(a.property(0x0e1d001f))
	if !ok {
		subject, _, _ := mapiReadUnicode(a.property(0x0037001f))
		normalized = strings.TrimPrefix(subject, prefix)
	}

	var hasNamed byte
	for tag := range a.values {
		if tag>>16 >= 0x8000 {
			hasNamed = 1
			break
		}
	}
	out = append(out, hasNamed)
	// MS-OXCMSG 2.2.1.9–10 limits the two fields together. Never split
	// a surrogate pair at the end of a long subject.
	remaining := 253
	for _, field := range []string{prefix, normalized} {
		for i, r := range field {
			n := utf16.RuneLen(r)
			if n > remaining {
				field = field[:i]
				break
			}
			remaining -= n
		}
		if field == "" {
			out = append(out, 1) // Empty TypedString, no terminator.
		} else {
			out = mapiUnicode(append(out, 4), field)
		}
	}
	return append(out, 0, 0, 0, 0, 0) // Empty recipient table.
}
