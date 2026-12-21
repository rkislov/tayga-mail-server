// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"encoding/json"
	"io"
	"slices"

	"github.com/tayga/tms/internal/meetingmedia"
)

// Empty PUTs refresh a lease. An explicit empty array clears the selection.
// Decode null elements separately, as decoding null into an int selects slot 0.
func readSubscriptions(body io.Reader) ([]int, bool) {
	d := json.NewDecoder(body)
	open, err := d.Token()
	if err == io.EOF {
		return nil, true
	}
	if err != nil || open != json.Delim('{') {
		return nil, false
	}
	key, err := d.Token()
	var wire []*int
	if err != nil || key != "slots" || d.Decode(&wire) != nil || wire == nil || len(wire) > meetingmedia.MaxVideoWindows {
		return nil, false
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') || d.Decode(new(json.RawMessage)) != io.EOF {
		return nil, false
	}
	slots := make([]int, len(wire))
	for i, slot := range wire {
		if slot == nil || *slot < 0 || *slot >= meetingmedia.MaxStageSize || slices.Contains(slots[:i], *slot) {
			return nil, false
		}
		slots[i] = *slot
	}
	return slots, true
}

func (p *peer) subscriptionLimit() int {
	if p.windows > 0 {
		return p.windows
	}
	return meetingmedia.SubscriptionSize
}

func (p *peer) validSubscriptions(slots []int, size int) bool {
	if size <= meetingmedia.StageSize || len(slots) > p.subscriptionLimit() {
		return false
	}
	for _, slot := range slots {
		if slot == p.slot || slot >= size {
			return false
		}
	}
	return true
}

// Each immutable binding connects one publisher to a fixed output position.
// A new pointer also distinguishes A -> B -> A from A.
type subscription struct {
	target *peer
	lane   int
	slot   int
}

type selection [meetingmedia.MaxVideoWindows]*subscription
type subscriberList []*subscription

func (s *selection) at(lane int) *subscription {
	if s == nil {
		return nil
	}
	return s[lane]
}

// Node.mu serializes writers. Readers load only the list for their publisher
// and check the receiver's current selection inside the outbound track lock.
// Copy only the affected lists and leave unchanged tracks running.
func (r *conference) subscribe(p *peer, slots []int) (changed []*subscription) {
	old := p.selection.Load()
	// Repeated leases often include the same complete page of cameras.
	// Avoid rebuilding or republishing an identical selection.
	if len(slots) == 0 && old == nil {
		return nil
	}
	if old != nil && (len(slots) == len(old) || old[len(slots)] == nil) {
		same := true
		for i, slot := range slots {
			if old[i] == nil || old[i].slot != slot {
				same = false
				break
			}
		}
		if same {
			return nil
		}
	}
	var next selection
	for lane := range p.subscriptionLimit() {
		before := old.at(lane)
		if before != nil {
			if lane < len(slots) && before.slot == slots[lane] {
				next[lane] = before
				continue
			}
			index := &r.listeners[before.slot]
			list := slices.DeleteFunc(slices.Clone(*index.Load()), func(s *subscription) bool { return s == before })
			index.Store(&list)
		}
		if lane < len(slots) {
			slot := slots[lane]
			next[lane] = &subscription{p, lane, slot}
			index := &r.listeners[slot]
			var list subscriberList
			if current := index.Load(); current != nil {
				list = *current
			}
			list = append(slices.Clip(list), next[lane])
			index.Store(&list)
			changed = append(changed, next[lane])
		}
	}
	if len(slots) == 0 {
		p.selection.Store(nil)
	} else {
		p.selection.Store(&next)
	}
	p.link.refresh()
	return changed
}

func (r *conference) requestForLane(p *peer, lane, media int) {
	if p.windows > 0 && media == screenMedia && lane != 0 {
		return
	}
	slot := lane
	if r.stageSize > meetingmedia.StageSize {
		s := p.selection.Load().at(lane)
		if s == nil {
			return
		}
		slot = s.slot
	}
	r.requestKeyframe(slot, media)
}
