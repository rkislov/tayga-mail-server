// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.

package flowsync

import (
	"bytes"
	"encoding/binary"

	"github.com/google/uuid"
)

const (
	mapiRPCHeaderSize = 8
	mapiRPCMaxPayload = 0x8000
	mapiRPCCompressed = 1
	mapiRPCXOR        = 2
	mapiRPCLast       = 4
)

type mapiReader struct {
	data []byte
	bad  bool
}

func (r *mapiReader) take(size int) []byte {
	if size < 0 || size > len(r.data) {
		r.bad = true
		return nil
	}
	out := r.data[:size]
	r.data = r.data[size:]
	return out
}

func (r *mapiReader) number(size int) uint64 {
	var buf [8]byte
	copy(buf[:], r.take(size))
	return binary.LittleEndian.Uint64(buf[:])
}

func (r *mapiReader) ascii(maxLength int) string {
	name, after, found := bytes.Cut(r.data, []byte{0})
	if !found || len(name) > maxLength {
		r.bad = true
		return ""
	}
	r.data = after
	return string(name)
}

func mapiASCII(out []byte, value string) []byte {
	for i := 0; i < len(value); i++ {
		switch b := value[i]; {
		case b == 0:
		case b < 0x80:
			out = append(out, b)
		case b&0xC0 != 0x80:
			out = append(out, '?')
		}
	}
	return append(out, 0)
}

func mapiGUID(out []byte, id uuid.UUID) []byte {
	out = binary.LittleEndian.AppendUint32(out, binary.BigEndian.Uint32(id[:4]))
	out = binary.LittleEndian.AppendUint16(out, binary.BigEndian.Uint16(id[4:6]))
	out = binary.LittleEndian.AppendUint16(out, binary.BigEndian.Uint16(id[6:8]))
	return append(out, id[8:]...)
}

// FlowSync does not advertise extended buffer packing, so an Execute request
// contains one RPC_HEADER_EXT followed by its ROP payload (MS-OXCRPC).
func mapiUnpackRPC(wire []byte) ([]byte, bool) {
	r := mapiReader{data: wire}
	version, flags := r.number(2), r.number(2)
	size, actual := int(r.number(2)), int(r.number(2))
	if r.bad || version != 0 || flags & ^uint64(mapiRPCCompressed|mapiRPCXOR|mapiRPCLast) != 0 ||
		flags&mapiRPCLast == 0 || size != len(r.data) || actual > mapiRPCMaxPayload {
		return nil, false
	}
	payload := r.data
	if flags&mapiRPCXOR != 0 {
		payload = bytes.Clone(payload)
		for i := range payload {
			payload[i] ^= 0xa5
		}
	}
	if flags&mapiRPCCompressed != 0 {
		if size >= actual {
			return nil, false
		}
		return mapiInflateRPC(payload, actual)
	}
	return payload, size == actual
}

func mapiPackRPC(payload []byte) []byte {
	header := binary.LittleEndian.AppendUint16(nil, 0)
	header = binary.LittleEndian.AppendUint16(header, mapiRPCLast)
	header = binary.LittleEndian.AppendUint16(header, uint16(len(payload)))
	header = binary.LittleEndian.AppendUint16(header, uint16(len(payload)))
	return append(header, payload...)
}

// MS-XCA Plain LZ77. The declared uncompressed length bounds the working
// buffer and every match before copying, including matches that overlap.
func mapiInflateRPC(input []byte, size int) ([]byte, bool) {
	r := mapiReader{data: input}
	out := make([]byte, 0, size)
	var flags uint64
	var bits int
	highNibble := -1
	for len(out) < size {
		if bits == 0 {
			flags, bits = r.number(4), 32
		}
		bits--
		if flags&(1<<bits) == 0 {
			literal := byte(r.number(1))
			if r.bad {
				return nil, false
			}
			out = append(out, literal)
			continue
		}
		token := r.number(2)
		offset, length := int(token>>3)+1, token&7
		if length == 7 {
			if highNibble < 0 {
				nibbles := r.number(1)
				length, highNibble = nibbles&15, int(nibbles>>4)
			} else {
				length, highNibble = uint64(highNibble), -1
			}
			if length == 15 {
				length = r.number(1)
				if length == 255 {
					length = r.number(2)
					if length == 0 {
						length = r.number(4)
					}
					if length < 22 {
						return nil, false
					}
					length -= 22
				}
				length += 15
			}
			length += 7
		}
		length += 3
		if r.bad || offset > len(out) || length > uint64(size-len(out)) {
			return nil, false
		}
		for range int(length) {
			out = append(out, out[len(out)-offset])
		}
	}
	// A compressor ending on a full flag word can emit the next, empty word.
	if bits == 0 && len(r.data) == 4 && binary.LittleEndian.Uint32(r.data) == ^uint32(0) {
		return out, true
	}
	return out, len(r.data) == 0
}
