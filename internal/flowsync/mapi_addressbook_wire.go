// SPDX-License-Identifier: Apache-2.0
package flowsync

import "encoding/binary"

const (
	nspiMaxRows             = 256
	nspiMaxRestrictionNodes = 128
	nspiMaxResponse         = 1 << 20
	nspiInvalidObject       = 0x80040108
	nspiInvalidCodePage     = 0x8004011e
	nspiInvalidLocale       = 0x8004011f
	nspiInvalidBookmark     = 0x80040405
	nspiTooComplex          = 0x80040117
	nspiTableTooBig         = 0x80040403
	nspiErrorsReturned      = 0x00040380
)

type nspiStat struct {
	sort, container, current                              uint32
	delta                                                 int32
	position, total, codePage, templateLocale, sortLocale uint32
}

func nspiReadStat(r *mapiReader) *nspiStat {
	if r.number(1) == 0 {
		return nil
	}
	return &nspiStat{
		sort: uint32(r.number(4)), container: uint32(r.number(4)), current: uint32(r.number(4)),
		delta: int32(r.number(4)), position: uint32(r.number(4)), total: uint32(r.number(4)),
		codePage: uint32(r.number(4)), templateLocale: uint32(r.number(4)), sortLocale: uint32(r.number(4)),
	}
}

func nspiAppendStat(out []byte, stat *nspiStat) []byte {
	if stat == nil {
		return append(out, 0)
	}
	out = append(out, 0xff)
	return append(out, mapiWords(stat.sort, stat.container, stat.current, uint32(stat.delta),
		stat.position, stat.total, stat.codePage, stat.templateLocale, stat.sortLocale)...)
}

func nspiReadUint32s(r *mapiReader, limit int) []uint32 {
	count := r.number(4)
	if count > uint64(min(limit, len(r.data)/4)) {
		r.bad = true
		return nil
	}
	out := make([]uint32, int(count))
	for i := range out {
		out[i] = uint32(r.number(4))
	}
	return out
}

func nspiReadOptionalUint32s(r *mapiReader, limit int) []uint32 {
	if r.number(1) == 0 {
		return nil
	}
	return nspiReadUint32s(r, limit)
}

func nspiAppendOptionalUint32s(out []byte, values []uint32) []byte {
	if values == nil {
		return append(out, 0)
	}
	out = binary.LittleEndian.AppendUint32(append(out, 0xff), uint32(len(values)))
	for _, v := range values {
		out = binary.LittleEndian.AppendUint32(out, v)
	}
	return out
}

func nspiAppendAux(out []byte) []byte {
	return binary.LittleEndian.AppendUint32(out, 0)
}

type nspiTaggedValue struct {
	tag   uint32
	value []byte // AddressBookPropertyValue, including any presence indicators
}

func nspiReadTaggedValue(r *mapiReader) nspiTaggedValue {
	tag := uint32(r.number(4))
	input := r.data
	nspiReadValue(r, uint16(tag))
	return nspiTaggedValue{tag: tag, value: input[:len(input)-len(r.data)]}
}

func nspiReadValue(r *mapiReader, kind uint16) {
	if kind&0x1000 != 0 {
		if r.number(1) == 0 {
			return
		}
		count := r.number(4)
		if count > uint64(min(mapiMaxDirectoryEntries, len(r.data))) {
			r.bad = true
			return
		}
		for range count {
			nspiReadValue(r, kind&^0x1000)
			if r.bad {
				return
			}
		}
		return
	}
	switch kind {
	case 0x0001: // PtypNull.
	case 0x000d: // PtypEmbeddedTable references a table, rather than embedding its rows.
		r.take(4)
	case 0x0102:
		if r.number(1) != 0 {
			r.take(int(r.number(4)))
		}
	case 0x001e:
		if r.number(1) != 0 {
			r.ascii(mapiMaxBody)
		}
	case 0x001f:
		if r.number(1) != 0 {
			nspiReadUnicode(r)
		}
	default:
		mapiReadDraftValue(r, kind, 1252)
	}
}

func nspiReadUnicode(r *mapiReader) string {
	name, after, ok := mapiReadUnicode(r.data)
	if !ok {
		r.bad = true
		return ""
	}
	r.data = after
	return name
}

func nspiAppendTaggedValues(out []byte, props []nspiTaggedValue) []byte {
	out = binary.LittleEndian.AppendUint32(out, uint32(len(props)))
	for _, prop := range props {
		out = binary.LittleEndian.AppendUint32(out, prop.tag)
		out = append(out, prop.value...)
	}
	return out
}

func nspiBinary(value []byte) []byte {
	return append(binary.LittleEndian.AppendUint32([]byte{0xff}, uint32(len(value))), value...)
}

func nspiString(value string, kind uint16, codePage uint32) []byte {
	if kind == 0x001f {
		return mapiUnicode([]byte{0xff}, mapiLimitText(value))
	}
	if kind == 0x001e {
		wire := mapiDirectoryString(mapiLimitText(value), codePage)
		if wire != nil {
			return append([]byte{0xff}, wire...)
		}
	}
	return nil
}

func nspiAppendRows(out []byte, tags []uint32, rows [][]byte) []byte {
	if rows == nil {
		return append(out, 0)
	}
	out = append(out, 0xff)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(tags)))
	for _, tag := range tags {
		out = binary.LittleEndian.AppendUint32(out, tag)
	}
	out = binary.LittleEndian.AppendUint32(out, uint32(len(rows)))
	for _, row := range rows {
		out = append(out, row...)
	}
	return out
}
