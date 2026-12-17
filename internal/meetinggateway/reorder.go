// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"sync/atomic"
	"time"

	"github.com/pion/rtp"
)

// Same-track packets from WebRTC may arrive late, including RTCP repairs.
// Hold only a short gap, without making on-time traffic pay a playout delay.
// TrackRemote.ReadRTP owns a fresh backing buffer for each received packet.
const repairWindow = 128

type repairStats struct {
	gaps, restored, expired, old atomic.Uint64
}

type videoReorder struct {
	borrowed    bool
	next        uint16
	started     bool
	saved       map[uint16]*rtp.Packet
	since       time.Time
	stamp       uint32
	lastRequest time.Time
}

// Called by the single reader for a selected H.26x track. Expiry is
// evaluated on arrival, including RTP time so a long silence or an IDR
// after a lost GOP cannot cause another full GOP to be skipped.
func (r *videoReorder) push(p *rtp.Packet, stats *repairStats, send func(*rtp.Packet), request func(uint16, uint16)) {
	if !r.started {
		r.started = true
		r.next = p.SequenceNumber
	}
	delta := int16(p.SequenceNumber - r.next)
	if delta < 0 {
		stats.old.Add(1)
		return
	}
	if delta == 0 && len(r.saved) == 0 {
		r.next++
		send(p)
		return
	}
	now := time.Now()
	if len(r.saved) == 0 {
		stats.gaps.Add(1)
		if r.saved == nil {
			r.saved = make(map[uint16]*rtp.Packet)
		}
		r.since, r.stamp = now, p.Timestamp
		if delta <= 17 && request != nil && now.Sub(r.lastRequest) >= 100*time.Millisecond {
			r.lastRequest = now
			request(r.next, uint16(delta))
		}
	}
	if r.borrowed {
		// The trunk reader reuses its UDP read buffer. Copy only if the
		// packet must outlive the read call, never on the fast path.
		p = p.Clone()
	}
	r.saved[p.SequenceNumber] = p
	expire := delta >= repairWindow || len(r.saved) >= repairWindow || now.Sub(r.since) >= 110*time.Millisecond ||
		int32(p.Timestamp-r.stamp) > 9900
	missed := false
	for len(r.saved) > 0 {
		if r.saved[r.next] == nil {
			if !expire {
				return
			}
			// Jump only to a real packet. Never fabricate missing fragments.
			var distance uint16 = 65535
			for seq := range r.saved {
				distance = min(distance, seq-r.next)
			}
			r.next += distance
			missed = true
		}
		pkt := r.saved[r.next]
		delete(r.saved, r.next)
		r.next++
		send(pkt)
	}
	if missed {
		stats.expired.Add(1)
	} else {
		stats.restored.Add(1)
	}
}
