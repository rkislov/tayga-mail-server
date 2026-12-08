// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"context"
	"encoding/binary"
	"strings"
	"unicode"

	"github.com/tayga/tms/internal/storage"
	"golang.org/x/text/unicode/norm"
)

type nspiRestriction struct {
	kind, relation byte
	tag, argument  uint32
	value          nspiTaggedValue
	children       []*nspiRestriction
}

func nspiReadRestriction(r *mapiReader, budget *int, depth int, taggedAddressBookValues bool) *nspiRestriction {
	if r.bad || *budget == 0 || depth == 16 {
		r.bad = true
		return nil
	}
	*budget--
	f := &nspiRestriction{kind: byte(r.number(1))}
	child := func() *nspiRestriction { return nspiReadRestriction(r, budget, depth+1, taggedAddressBookValues) }
	value := func() nspiTaggedValue { return nspiReadFilterValue(r, taggedAddressBookValues) }
	switch f.kind {
	case 0, 1:
		count := r.number(4)
		if count > uint64(*budget) {
			r.bad = true
			return nil
		}
		for range count {
			f.children = append(f.children, child())
		}
	case 2:
		f.children = append(f.children, child())
	case 3:
		f.argument, f.tag = uint32(r.number(4)), uint32(r.number(4))
		f.value = value()
	case 4:
		f.relation, f.tag = byte(r.number(1)), uint32(r.number(4))
		f.value = value()
	case 5, 6, 7:
		f.relation, f.tag, f.argument = byte(r.number(1)), uint32(r.number(4)), uint32(r.number(4))
	case 8:
		f.tag = uint32(r.number(4))
	case 9, 11:
		f.argument = uint32(r.number(4))
		f.children = append(f.children, child())
	case 10:
		count := r.number(1)
		for range count {
			value()
		}
		if r.number(1) != 0 {
			f.children = append(f.children, child())
		}
	default:
		r.bad = true
	}
	return f
}

// RestrictionData uses TaggedPropertyValue from MS-OXCDATA. Some NSPI clients
// also send the address-book variant with a presence byte on variable values.
func nspiReadFilterValue(r *mapiReader, addressBook bool) nspiTaggedValue {
	if addressBook {
		return nspiReadTaggedValue(r)
	}
	tag := uint32(r.number(4))
	input := r.data
	var variable bool
	switch uint16(tag) {
	case 0x001e:
		r.ascii(mapiMaxBody)
		variable = true
	case 0x001f:
		nspiReadUnicode(r)
		variable = true
	case 0x0102:
		r.take(int(r.number(4)))
		variable = true
	default:
		nspiReadValue(r, uint16(tag))
	}
	value := input[:len(input)-len(r.data)]
	if variable {
		value = append([]byte{0xff}, value...)
	}
	return nspiTaggedValue{tag: tag, value: value}
}

func (f *nspiRestriction) supported() bool {
	switch f.kind {
	case 3:
		return f.argument&0xffff <= 2
	case 4, 5, 7:
		return f.relation <= 5
	case 6:
		return f.relation <= 1
	case 9, 11:
		return false
	}
	for _, c := range f.children {
		if c == nil || !c.supported() {
			return false
		}
	}
	return true
}

func nspiRel(comp int, relation byte) bool {
	switch relation {
	case 0:
		return comp < 0
	case 1:
		return comp <= 0
	case 2:
		return comp > 0
	case 3:
		return comp >= 0
	case 4:
		return comp == 0
	case 5:
		return comp != 0
	}
	return false
}

func nspiCompareValues(a, b nspiTaggedValue, page uint32) int {
	if x, ok := nspiText(a, page); ok {
		if y, ok := nspiText(b, page); ok {
			return strings.Compare(strings.ToLower(x), strings.ToLower(y))
		}
	}
	if len(a.value) == 4 && len(b.value) == 4 && uint16(a.tag) == 3 && uint16(b.tag) == 3 {
		x, y := int32(binary.LittleEndian.Uint32(a.value)), int32(binary.LittleEndian.Uint32(b.value))
		if x < y {
			return -1
		}
		if x > y {
			return 1
		}
		return 0
	}
	return bytes.Compare(a.value, b.value)
}

func nspiFuzzy(s string, flags uint32) string {
	if flags&0x50000 != 0 {
		s = strings.ToLower(s)
	}
	if flags&0x60000 != 0 {
		return strings.Map(func(r rune) rune {
			if unicode.Is(unicode.Mn, r) {
				return -1
			}
			return r
		}, norm.NFD.String(s))
	}
	return s
}

func (f *nspiRestriction) matches(s *mapiDirectorySession, ctx context.Context, store storage.Driver, entry nspiEntry, page uint32) bool {
	recurse := func(c *nspiRestriction) bool { return c.matches(s, ctx, store, entry, page) }
	switch f.kind {
	case 0:
		for _, c := range f.children {
			if !recurse(c) {
				return false
			}
		}
		return true
	case 1:
		for _, c := range f.children {
			if recurse(c) {
				return true
			}
		}
		return false
	case 2:
		return !recurse(f.children[0])
	case 10:
		return len(f.children) == 0 || recurse(f.children[0])
	}
	if f.tag>>16 == 0x360c && (f.kind == 3 || f.kind == 4) {
		name, ok := nspiText(f.value, page)
		if !ok || name == "" {
			return false
		}
		name = strings.ToLower(name)
		return strings.Contains(strings.ToLower(entry.name()), name) || strings.HasPrefix(strings.ToLower(entry.email()), name)
	}
	tag := nspiTypedTag(f.tag)
	value := s.value(ctx, store, entry, tag, page, 0)
	if value == nil {
		return false
	}
	a := nspiTaggedValue{tag: tag, value: value}
	switch f.kind {
	case 3:
		if uint16(tag) == 0x0102 && uint16(f.value.tag) == 0x0102 {
			left, right := nspiBinaryPayload(value), nspiBinaryPayload(f.value.value)
			if left == nil || right == nil {
				return false
			}
			switch f.argument & 0xffff {
			case 0:
				return bytes.Equal(left, right)
			case 1:
				return bytes.Contains(left, right)
			case 2:
				return bytes.HasPrefix(left, right)
			}
		}
		left, ok := nspiText(a, page)
		right, ok2 := nspiText(f.value, page)
		if !ok || !ok2 {
			return false
		}
		left, right = nspiFuzzy(left, f.argument), nspiFuzzy(right, f.argument)
		switch f.argument & 0xffff {
		case 0:
			return left == right
		case 1:
			return strings.Contains(left, right)
		case 2:
			return strings.HasPrefix(left, right)
		}
	case 4:
		return nspiRel(nspiCompareValues(a, f.value, page), f.relation)
	case 5:
		otherTag := nspiTypedTag(f.argument)
		other := s.value(ctx, store, entry, otherTag, page, 0)
		return other != nil && nspiRel(nspiCompareValues(a, nspiTaggedValue{tag: otherTag, value: other}, page), f.relation)
	case 6:
		return uint16(tag) == 3 && len(value) == 4 && ((binary.LittleEndian.Uint32(value)&f.argument != 0) == (f.relation != 0))
	case 7:
		if uint32(len(value)) < f.argument {
			return nspiRel(-1, f.relation)
		}
		if uint32(len(value)) > f.argument {
			return nspiRel(1, f.relation)
		}
		return nspiRel(0, f.relation)
	case 8:
		return true
	}
	return false
}

func nspiBinaryPayload(wire []byte) []byte {
	if len(wire) < 5 || wire[0] == 0 || uint64(binary.LittleEndian.Uint32(wire[1:])) != uint64(len(wire)-5) {
		return nil
	}
	return wire[5:]
}
