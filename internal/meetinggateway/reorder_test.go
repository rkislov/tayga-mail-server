// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/rtp"
)

func TestVideoReorderRepair(t *testing.T) {
	var r videoReorder
	var stats repairStats
	var got []uint16
	var requests int
	for _, seq := range []uint16{65533, 0, 1, 1, 65535, 65534, 2, 65534} {
		r.push(&rtp.Packet{Header: rtp.Header{SequenceNumber: seq}}, &stats,
			func(p *rtp.Packet) { got = append(got, p.SequenceNumber) },
			func(from, n uint16) {
				if from != 65534 || n != 2 {
					t.Fatal("bad NACK", from, n)
				}
				requests++
			})
	}
	if !slices.Equal(got, []uint16{65533, 65534, 65535, 0, 1, 2}) || requests != 1 ||
		stats.gaps.Load() != 1 || stats.restored.Load() != 1 || stats.old.Load() != 1 || stats.expired.Load() != 0 {
		t.Fatal("incorrect repair", got, requests)
	}
}

func TestVideoReorderBounds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var r videoReorder
		var stats repairStats
		var got []uint16
		add := func(seq uint16, ts uint32) {
			r.push(&rtp.Packet{Header: rtp.Header{SequenceNumber: seq, Timestamp: ts}}, &stats,
				func(p *rtp.Packet) { got = append(got, p.SequenceNumber) }, nil)
			if len(r.saved) >= repairWindow {
				t.Fatal("excessive buffered data")
			}
		}
		add(0, 0)
		add(2, 3000)
		if len(got) != 1 {
			t.Fatal("did not wait for missing fragment")
		}
		time.Sleep(111 * time.Millisecond)
		add(3, 6000)
		add(1, 3000)
		add(5, 9000)
		add(6, 27000)
		add(3000, 30000)
		if !slices.Equal(got, []uint16{0, 2, 3, 5, 6, 3000}) || stats.expired.Load() != 3 || len(r.saved) != 0 {
			t.Fatal("stale frames after loss", got)
		}
	})
}

func TestVideoReorderBorrowed(t *testing.T) {
	r := videoReorder{borrowed: true}
	var stats repairStats
	var wire [1]byte
	var got []byte
	for _, seq := range []byte{1, 3, 2, 4} {
		wire[0] = seq
		p := &rtp.Packet{Header: rtp.Header{SequenceNumber: uint16(seq)}, Payload: wire[:]}
		r.push(p, &stats, func(pkt *rtp.Packet) { got = append(got, pkt.Payload[0]) }, nil)
	}
	if !slices.Equal(got, []byte{1, 2, 3, 4}) {
		t.Fatal(got)
	}
}
