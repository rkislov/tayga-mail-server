// SPDX-License-Identifier: Apache-2.0
package meetings

import (
	"github.com/tayga/tms/internal/meetingmedia"
	"testing"
)

func TestClusterInventoryComparison(t *testing.T) {
	expected := map[string]*member{
		"ready":    {slot: 0, ready: true},
		"pending":  {slot: 1},
		"listener": {slot: -1, ready: true},
	}
	for _, tc := range []struct {
		name  string
		peers []meetingmedia.InventoryPeer
		want  MediaObservation
	}{
		{"pending offer is optional", []meetingmedia.InventoryPeer{{ID: "ready", Slot: 0, Ready: true}, {ID: "listener", Slot: -1, Ready: true}}, MediaObservation{Status: "ok", Matched: 2}},
		{"wrong slot, missing peer, other peer", []meetingmedia.InventoryPeer{{ID: "ready", Slot: 2, Ready: true}, {ID: "other", Slot: -1, Ready: true}}, MediaObservation{Status: "diverged", Missing: 1, Unexpected: 1, Mismatched: 1}},
		{"SDP differs", []meetingmedia.InventoryPeer{{ID: "ready", Slot: 0}, {ID: "pending", Slot: 1, Ready: true}, {ID: "listener", Slot: -1, Ready: true}}, MediaObservation{Status: "diverged", Matched: 1, Mismatched: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got MediaObservation
			compareInventory(&got, expected, meetingmedia.Inventory{Peers: tc.peers})
			if got != tc.want {
				t.Fatalf("got %+v want %+v", got, tc.want)
			}
		})
	}
}
