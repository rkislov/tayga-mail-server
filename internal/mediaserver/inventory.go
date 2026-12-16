// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/tayga/tms/internal/meetingmedia"
)

func (n *Node) serveInventory(w http.ResponseWriter, r *http.Request, roomID string) {
	g, valid := readGeneration(r.Header)
	if !valid {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if g.number == 0 {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}

	// Observation must not install a floor, extend a lease, or preempt a
	// pending offer. Copy the room and check its owner under the same lock.
	n.mu.Lock()
	mark, known := n.generations[roomID]
	if !known {
		n.mu.Unlock()
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if mark.commandGeneration != g {
		n.mu.Unlock()
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	peers := []meetingmedia.InventoryPeer{}
	if room := n.rooms[roomID]; room != nil {
		peers = make([]meetingmedia.InventoryPeer, 0, len(room.peers))
		for _, p := range room.peers {
			peers = append(peers, meetingmedia.InventoryPeer{ID: p.id, Slot: p.slot, Ready: p.pc != nil})
		}
	}
	n.mu.Unlock()

	slices.SortFunc(peers, func(a, b meetingmedia.InventoryPeer) int { return strings.Compare(a.ID, b.ID) })
	g.acknowledge(w.Header())
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(meetingmedia.Inventory{Peers: peers})
}
