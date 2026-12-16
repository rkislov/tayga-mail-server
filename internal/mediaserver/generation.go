// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/meetingmedia"
)

// Keep a floor throughout a room's lifetime and well past the maximum
// signaling timeout after removal. Never evict a live floor to admit another.
const (
	generationRetention = 10 * time.Minute
	maxGenerationMarks  = 16384
)

type commandGeneration struct {
	number int64
	boot   uuid.UUID
}

type generationMark struct {
	commandGeneration
	until time.Time
}

func readGeneration(h http.Header) (commandGeneration, bool) {
	numbers, boots := h.Values(meetingmedia.GenerationHeader), h.Values(meetingmedia.IncarnationHeader)
	if len(numbers) == 0 && len(boots) == 0 {
		return commandGeneration{}, true // standalone peer command
	}
	if len(numbers) != 1 || len(boots) != 1 {
		return commandGeneration{}, false
	}
	n, err := strconv.ParseInt(numbers[0], 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != numbers[0] {
		return commandGeneration{}, false
	}
	boot, err := uuid.Parse(boots[0])
	if err != nil || boot == uuid.Nil || boot.String() != boots[0] {
		return commandGeneration{}, false
	}
	return commandGeneration{n, boot}, true
}

func (g commandGeneration) acknowledge(h http.Header) {
	if g.number != 0 {
		h.Set(meetingmedia.GenerationHeader, strconv.FormatInt(g.number, 10))
		h.Set(meetingmedia.IncarnationHeader, g.boot.String())
	}
}

func (g commandGeneration) stale(floor generationMark) bool {
	return g.number < floor.number || g.number == floor.number && g.boot != floor.boot
}

// Caller holds Node.mu across acceptance and the corresponding mutation.
// The zero value is allowed only until the first generation claim.
func (n *Node) acceptGeneration(room string, g commandGeneration) error {
	if n.ctx.Err() != nil {
		return meetingmedia.ErrUnavailable
	}
	floor, exists := n.generations[room]
	if g.stale(floor) {
		return meetingmedia.ErrGeneration
	}
	if g.number != 0 {
		if !exists && len(n.generations) >= maxGenerationMarks {
			return meetingmedia.ErrUnavailable
		}
		if r := n.rooms[room]; r != nil && g.number > floor.number {
			// A pending offer is absent from the published routes. Relinquish
			// just its provisional slot so a new owner need not wait for ICE.
			// The old completion checks both the floor and the peer pointer.
			for id, p := range r.peers {
				if p.pc == nil {
					delete(r.peers, id)
					n.peers--
				}
			}
		}
		n.generations[room] = generationMark{g, time.Now().Add(generationRetention)}
	}
	return nil
}

func generationError(w http.ResponseWriter, err error) {
	if err == meetingmedia.ErrGeneration {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	w.WriteHeader(http.StatusServiceUnavailable)
}

func (n *Node) advanceGeneration(w http.ResponseWriter, r *http.Request, room string) {
	g, valid := readGeneration(r.Header)
	if !valid {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	n.mu.Lock()
	err := n.acceptGeneration(room, g)
	n.mu.Unlock()
	if err != nil {
		generationError(w, err)
		return
	}
	if g.number == 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	g.acknowledge(w.Header())
	w.WriteHeader(http.StatusNoContent)
}
