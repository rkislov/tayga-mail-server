// SPDX-License-Identifier: Apache-2.0
package meetinggateway

import (
	"encoding/binary"

	"github.com/pion/rtp"
)

// Single-layer HEVC, without decoding-order fields, as negotiated in SDP.
// Assemble fragments directly into the bounded picture. Never keep slices
// pointing into the read buffer, which is reused on the next UDP read.
func (v *videoEncoder) appendHEVC(p *rtp.Packet) bool {
	b := p.Payload
	if len(b) < 3 || b[0]&0x81 != 0 || b[1]&0xf8 != 0 || b[1]&7 == 0 {
		return false
	}
	kind := (b[0] >> 1) & 63
	if kind != 49 && v.hevcFragment != 0 {
		return false
	}
	appendNAL := func(nal []byte) bool {
		if len(nal) < 3 || nal[0]&0x81 != 0 || nal[1]&0xf8 != 0 || nal[1]&7 == 0 || nal[0]>>1 >= 48 || len(v.unit.payload)+len(nal)+4 > maxVideoBytes {
			return false
		}
		v.unit.payload = append(v.unit.payload, 0, 0, 0, 1)
		v.unit.payload = append(v.unit.payload, nal...)
		return true
	}
	switch kind {
	case 48: // aggregation packet
		count := 0
		for b = b[2:]; len(b) > 0; {
			if len(b) < 2 {
				return false
			}
			n := int(binary.BigEndian.Uint16(b))
			if n > len(b)-2 || !appendNAL(b[2:2+n]) {
				return false
			}
			b = b[2+n:]
			count++
		}
		return count >= 2
	case 49: // fragmentation unit
		if len(b) < 4 || b[2]&63 >= 48 {
			return false
		}
		start, end := b[2]&128 != 0, b[2]&64 != 0
		first := b[2] << 1 & 0x7e
		id := uint16(first)<<8 | uint16(b[1])
		if start && end || p.Marker && !end || start != (v.hevcFragment == 0) || !start && id != v.hevcFragment {
			return false
		}
		if start {
			v.hevcFragment = id
			v.unit.payload = append(v.unit.payload, 0, 0, 0, 1, first, b[1])
		}
		if end {
			v.hevcFragment = 0
		}
		if len(v.unit.payload)+len(b)-3 > maxVideoBytes {
			return false
		}
		v.unit.payload = append(v.unit.payload, b[3:]...)
		return true
	default:
		return appendNAL(b)
	}
}

// Read only the fixed SPS prefix, unescaping emulation-prevention bytes.
// Main profile, main tier, level up to 3.1. Reject other profiles even
// when the terminal advertised Main during signaling.
func hevcMain(sps []byte) bool {
	var prefix [13]byte
	n, zeros := 0, 0
	for _, b := range sps {
		if zeros == 2 && b == 3 {
			zeros = 0
			continue
		}
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
		prefix[n] = b
		n++
		if n == len(prefix) {
			return prefix[1] == 1 && prefix[12] > 0 && prefix[12] <= 93
		}
	}
	return false
}

func relayableHEVC(data []byte) bool {
	var vps, sps, pps, key bool
	for len(data) > 0 {
		var n []byte
		n, data = nextNAL(data)
		if len(n) < 3 || n[0]&0x81 != 0 || n[1]&0xf8 != 0 || n[1]&7 == 0 || n[0]>>1 >= 48 {
			return false
		}
		switch n[0] >> 1 {
		case 32:
			vps = true
		case 33:
			if !hevcMain(n[2:]) {
				return false
			}
			sps = true
		case 34:
			pps = true
		case 16, 17, 18, 19, 20, 21:
			key = true
		}
	}
	return vps && sps && pps && key
}

// Parameters are scoped to this publication. Do not mix a partial new
// configuration with old VPS/SPS/PPS from a different sequence.
type hevcHeaders struct{ data []byte }

func (h *hevcHeaders) withParameters(u accessUnit) accessUnit {
	var sets [3][]byte
	for b := u.payload; len(b) > 0; {
		var n []byte
		n, b = nextNAL(b)
		if len(n) < 3 {
			return u
		}
		kind := n[0] >> 1
		if kind >= 32 && kind <= 34 {
			if len(n) > 4096 {
				return u
			}
			sets[kind-32] = n
		}
	}
	if len(sets[0]) > 0 && len(sets[1]) > 0 && len(sets[2]) > 0 {
		h.data = h.data[:0]
		for _, n := range sets {
			h.data = append(h.data, 0, 0, 0, 1)
			h.data = append(h.data, n...)
		}
	} else if sets[0] == nil && sets[1] == nil && sets[2] == nil && len(h.data) > 0 && len(h.data)+len(u.payload) <= maxVideoBytes {
		u.payload = append(h.data[:len(h.data):len(h.data)], u.payload...)
	}
	return u
}
