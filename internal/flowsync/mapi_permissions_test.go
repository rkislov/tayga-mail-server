// SPDX-License-Identifier: Apache-2.0
package flowsync

import "testing"

func TestMAPICollectionRights(t *testing.T) {
	for _, tt := range []struct {
		level               string
		basic, withFreeBusy uint32
	}{
		{"read", 0x401, 0x1c01},
		{"write", 0x463, 0x1c63},
		{"freebusy", 0, 0x800},
		{"", 0, 0},
		{"unknown", 0, 0},
	} {
		for flag, want := range map[bool]uint32{false: tt.basic, true: tt.withFreeBusy} {
			if got := mapiCollectionRights(tt.level, flag); got != want {
				t.Errorf("rights for %q, IncludeFreeBusy=%t: got %#x, want %#x", tt.level, flag, got, want)
			}
		}
	}
}
