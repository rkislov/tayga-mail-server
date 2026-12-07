// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.

package flowsync

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestMAPIUnpackCompressedRPC(t *testing.T) {
	// Two literal bytes followed by a match of length eight at distance two.
	compressed := []byte{0, 0, 0, 0x20, 'A', 'B', 0x0d, 0}
	encode := func(payload []byte, size uint16, flags uint16) []byte {
		data := binary.LittleEndian.AppendUint16([]byte{0, 0}, flags)
		data = binary.LittleEndian.AppendUint16(data, uint16(len(payload)))
		data = binary.LittleEndian.AppendUint16(data, size)
		for _, value := range payload {
			if flags&mapiRPCXOR != 0 {
				value ^= 0xa5
			}
			data = append(data, value)
		}
		return data
	}
	for _, flags := range []uint16{mapiRPCLast | mapiRPCCompressed, mapiRPCLast | mapiRPCCompressed | mapiRPCXOR} {
		data, ok := mapiUnpackRPC(encode(compressed, 10, flags))
		if !ok || !bytes.Equal(data, []byte("ABABABABAB")) {
			t.Fatalf("decode with flags %#x = %q, valid %t", flags, data, ok)
		}
	}
	for _, frame := range [][]byte{
		encode(compressed[:7], 10, mapiRPCLast|mapiRPCCompressed),
		encode(compressed, 9, mapiRPCLast|mapiRPCCompressed),
		encode(compressed, 10, mapiRPCCompressed),
		encode(compressed, mapiRPCMaxPayload+1, mapiRPCLast|mapiRPCCompressed),
		encode(append(bytes.Clone(compressed[:6]), 0x15, 0), 10, mapiRPCLast|mapiRPCCompressed),
	} {
		if value, ok := mapiUnpackRPC(frame); ok {
			t.Errorf("malformed frame %x decoded to %x", frame, value)
		}
	}
}
