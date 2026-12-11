// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"encoding/binary"

	"github.com/google/uuid"
)

var mapiPropertySetAddress = uuid.MustParse("00062004-0000-0000-c000-000000000046")
var mapiPropertySetAppointment = uuid.MustParse("00062002-0000-0000-c000-000000000046")
var mapiPropertySetNote = uuid.MustParse("0006200e-0000-0000-c000-000000000046")
var mapiPropertySetTask = uuid.MustParse("00062003-0000-0000-c000-000000000046")
var mapiPropertySetStandard = uuid.MustParse("00020328-0000-0000-c000-000000000046")

// These standard LIDs are distinct and immutable. Using them as the assigned
// IDs keeps the mapping stable across sessions without allocating user names.
func mapiNamedSet(id uint16) uuid.UUID {
	switch id {
	case 0x8005, 0x8080, 0x8082, 0x8083, 0x8093:
		return mapiPropertySetAddress
	case 0x8205, 0x8208, 0x820d, 0x820e, 0x8215:
		return mapiPropertySetAppointment
	case 0x8b00:
		return mapiPropertySetNote
	case 0x8101, 0x8102, 0x8104, 0x8105, 0x810f, 0x811c:
		return mapiPropertySetTask
	default:
		return uuid.Nil
	}
}

func mapiIDsFromNames(r *mapiReader, index int, accessible bool) []byte {
	r.take(1) // The static property registry cannot allocate arbitrary names.
	count := int(r.number(2))
	if count > mapiMaxColumns {
		r.bad = true
		return nil
	}
	out := binary.LittleEndian.AppendUint16(mapiROPResult(ropIDsFromNames, index, 0), uint16(count))
	for range count {
		kind := r.number(1)
		guid := r.take(16)
		var id uint16
		switch kind {
		case 0:
			lid := r.number(4)
			if lid <= 0xffff {
				set := mapiNamedSet(uint16(lid))
				if lid < 0x8000 && bytes.Equal(guid, mapiGUID(nil, mapiPropertySetStandard)) ||
					set != uuid.Nil && bytes.Equal(guid, mapiGUID(nil, set)) {
					id = uint16(lid)
				}
			}
		case 1:
			r.take(int(r.number(1))) // NameSize includes the terminating UTF-16 zero.
		case 0xff:
		default:
			r.bad = true
			return nil
		}
		out = binary.LittleEndian.AppendUint16(out, id)
	}
	if !accessible {
		return mapiROPResult(ropIDsFromNames, index, mapiInvalidObject)
	}
	return out
}

func mapiNamesFromIDs(r *mapiReader, index int, accessible bool) []byte {
	count := int(r.number(2))
	if count > mapiMaxColumns {
		r.bad = true
		return nil
	}
	out := binary.LittleEndian.AppendUint16(mapiROPResult(ropNamesFromIDs, index, 0), uint16(count))
	for range count {
		id := uint16(r.number(2))
		set := mapiNamedSet(id)
		if id < 0x8000 {
			set = mapiPropertySetStandard
		}
		if set == uuid.Nil {
			out = mapiGUID(append(out, 0xff), uuid.Nil)
		} else {
			out = binary.LittleEndian.AppendUint32(mapiGUID(append(out, 0), set), uint32(id))
		}
	}
	if !accessible {
		return mapiROPResult(ropNamesFromIDs, index, mapiInvalidObject)
	}
	return out
}
