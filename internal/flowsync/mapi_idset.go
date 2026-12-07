// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"encoding/binary"
	"slices"
	"sort"
)

type mapiIDRange struct{ first, last uint64 }
type mapiIDSet []mapiIDRange

func mapiWireCounter(value []byte) uint64 {
	var padded [8]byte
	copy(padded[2:], value)
	return binary.BigEndian.Uint64(padded[:])
}

func mapiGlobalCounter(id uint64) uint64 {
	return mapiWireCounter(binary.LittleEndian.AppendUint64(nil, id)[2:])
}

func mapiReplicaID(counter uint64) uint64 {
	return binary.LittleEndian.Uint64(binary.BigEndian.AppendUint64(nil, counter)) | 1
}

func mapiNormalizeIDSet(set mapiIDSet) mapiIDSet {
	slices.SortFunc(set, func(a, b mapiIDRange) int {
		if a.first < b.first {
			return -1
		}
		if a.first > b.first {
			return 1
		}
		return 0
	})
	merged := set[:0]
	for _, span := range set {
		if len(merged) == 0 || span.first > merged[len(merged)-1].last+1 {
			merged = append(merged, span)
		} else {
			last := &merged[len(merged)-1].last
			*last = max(*last, span.last)
		}
	}
	return merged
}

func (set mapiIDSet) has(id uint64) bool {
	i := sort.Search(len(set), func(i int) bool { return set[i].last >= id })
	return i < len(set) && set[i].first <= id
}

func (set mapiIDSet) minus(other mapiIDSet) mapiIDSet {
	var result mapiIDSet
	i := 0
	for _, span := range set {
		for i < len(other) && other[i].last < span.first {
			i++
		}
		for j := i; j < len(other) && other[j].first <= span.last; j++ {
			if other[j].first > span.first {
				result = append(result, mapiIDRange{span.first, other[j].first - 1})
			}
			span.first = max(span.first, other[j].last+1)
			if span.first > span.last {
				break
			}
		}
		if span.first <= span.last {
			result = append(result, span)
		}
	}
	return result
}

// The state properties use REPLGUID. Delete and read notifications use REPLID.
func mapiEncodeIDSet(replica []byte, set mapiIDSet) []byte {
	if len(set) == 0 {
		return nil
	}
	out := bytes.Clone(replica)
	for _, span := range set {
		first := binary.BigEndian.AppendUint64(nil, span.first)[2:]
		if span.first == span.last {
			out = append(append(out, 6), first...)
		} else {
			last := binary.BigEndian.AppendUint64(nil, span.last)[2:]
			out = append(append(append(out, 0x52), first...), last...)
		}
	}
	return append(out, 0)
}

func mapiDecodeIDSet(data, replica []byte) (mapiIDSet, bool) {
	r := mapiReader{data: data}
	var set mapiIDSet
	for len(r.data) != 0 {
		known := bytes.Equal(r.take(len(replica)), replica)
		spans, ok := mapiDecodeGlobset(&r, known)
		if !ok {
			return nil, false
		}
		set = append(set, spans...)
		if len(set) > mapiSyncMaxRanges {
			return nil, false
		}
	}
	return mapiNormalizeIDSet(set), true
}

func mapiDecodeGlobset(r *mapiReader, known bool) (mapiIDSet, bool) {
	var set mapiIDSet
	var prefix [6]byte
	var stack [6]int
	size, depth := 0, 0
	add := func(first, last uint64) {
		if known {
			set = append(set, mapiIDRange{first, last})
		}
	}
	for !r.bad && len(r.data) != 0 && len(set) <= mapiSyncMaxRanges {
		switch cmd := int(r.number(1)); {
		case cmd == 0:
			return set, depth == 0
		case cmd >= 1 && cmd <= 6-size:
			copy(prefix[size:], r.take(cmd))
			if size+cmd == 6 {
				id := mapiWireCounter(prefix[:])
				add(id, id)
			} else {
				stack[depth] = cmd
				depth++
				size += cmd
			}
		case cmd == 0x50 && depth > 0:
			depth--
			size -= stack[depth]
		case cmd == 0x42 && size == 5:
			start, bits := int(r.number(1)), byte(r.number(1))
			prefix[5] = byte(start)
			first := mapiWireCounter(prefix[:])
			add(first, first)
			for i := 0; i < 8; i++ {
				if bits&(1<<i) != 0 {
					if start+1+i > 255 {
						return nil, false
					}
					id := first + uint64(1+i)
					add(id, id)
				}
			}
		case cmd == 0x52:
			copy(prefix[size:], r.take(6-size))
			first := mapiWireCounter(prefix[:])
			copy(prefix[size:], r.take(6-size))
			last := mapiWireCounter(prefix[:])
			if first > last {
				return nil, false
			}
			add(first, last)
		default:
			return nil, false
		}
	}
	return nil, false
}
