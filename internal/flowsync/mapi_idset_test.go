// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"slices"
	"testing"
)

func TestMAPIIDSetWireRanges(t *testing.T) {
	replica := []byte{1, 0}
	wire := []byte{1, 0,
		3, 0, 0, 0, // push the first half of the common prefix
		2, 0x78, 0x2e,
		0x52, 0x1d, 0x22, // range with one-byte bounds
		0x42, 0x23, 0x05, // 0x23, 0x24 and 0x26
		0x50, 0x50, 0,
	}
	got, ok := mapiDecodeIDSet(wire, replica)
	want := mapiIDSet{{0x782e1d, 0x782e24}, {0x782e26, 0x782e26}}
	if !ok || !slices.Equal(got, want) {
		t.Fatalf("decoded = %v, ok = %v", got, ok)
	}
	if decoded, ok := mapiDecodeIDSet(mapiEncodeIDSet(replica, want), replica); !ok || !slices.Equal(want, decoded) {
		t.Fatalf("round trip = %v, ok = %v", decoded, ok)
	}
	if diff := got.minus(mapiIDSet{{0x782e1f, 0x782e21}, {0x782e24, 0x782e26}}); !slices.Equal(diff,
		mapiIDSet{{0x782e1d, 0x782e1e}, {0x782e22, 0x782e23}}) {
		t.Fatalf("set difference = %v", diff)
	}
	for i := 1; i < len(wire); i++ {
		if _, ok := mapiDecodeIDSet(wire[:i], replica); ok {
			t.Fatalf("accepted truncated GLOBSET %x", wire[:i])
		}
	}
	const counter = 0x123456789abc
	if mapiGlobalCounter(mapiReplicaID(counter)) != counter || uint16(mapiReplicaID(counter)) != 1 {
		t.Fatal("replica ID does not round-trip the six-byte counter")
	}
}
