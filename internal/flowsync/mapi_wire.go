// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.

package flowsync

import (
	"bytes"
	"encoding/binary"
	"strings"
	"unicode/utf16"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/storage"
)

// MAPI/HTTP wire bodies use little-endian fields and unaligned strings.
func mapiWords(values ...uint32) []byte {
	out := make([]byte, 0, len(values)*4)
	for _, value := range values {
		out = binary.LittleEndian.AppendUint32(out, value)
	}
	return out
}

func mapiUnicode(out []byte, value string) []byte {
	for _, unit := range utf16.Encode([]rune(strings.ReplaceAll(value, "\x00", ""))) {
		out = binary.LittleEndian.AppendUint16(out, unit)
	}
	return append(out, 0, 0)
}

func mapiReadUnicode(body []byte) (string, []byte, bool) {
	units := make([]uint16, 0, min(len(body)/2, 256))
	for len(body) >= 2 && len(units) < 1024 {
		unit := binary.LittleEndian.Uint16(body)
		body = body[2:]
		if unit == 0 {
			return string(utf16.Decode(units)), body, true
		}
		units = append(units, unit)
	}
	return "", nil, false
}

func mapiValidAux(body []byte) bool {
	return len(body) >= 4 && uint64(binary.LittleEndian.Uint32(body)) == uint64(len(body)-4)
}

const mapiRecipientPrefix = "/o=Tayga/ou=FlowSync/cn=Recipients/cn="
const mapiServerDN = "/o=Tayga/ou=FlowSync/cn=Configuration/cn=Servers/cn=Tayga"

func mapiOwnDN(user *storage.User, value string) bool {
	return strings.EqualFold(value, mapiRecipientPrefix+user.ID) || strings.EqualFold(value, user.Email)
}

func mapiConnectStatus(body []byte, user *storage.User) int {
	dn, values, found := bytes.Cut(body, []byte{0})
	// Four DWORDs precede the auxiliary payload size.
	if !found || len(dn) == 0 || len(dn) > 1024 || len(values) < 20 || !mapiValidAux(values[16:]) {
		return mapiInvalidBody
	}
	if !mapiOwnDN(user, string(dn)) {
		return mapiNoPrivilege
	}
	return 0
}

func mapiConnectResponse(user *storage.User) []byte {
	name := user.DisplayName
	if name == "" {
		name = user.Email
	}
	response := append(mapiWords(0, 0, 60_000, 3, 500), mapiRecipientPrefix...)
	response = append(response, 0)
	response = mapiUnicode(response, name)
	return binary.LittleEndian.AppendUint32(response, 0)
}

func mapiBindStatus(body []byte) int {
	if len(body) < 9 || body[4] > 1 {
		return mapiInvalidBody
	}
	offset := 5
	if body[4] != 0 {
		offset += 36 // optional STAT
	}
	if len(body) < offset || !mapiValidAux(body[offset:]) {
		return mapiInvalidBody
	}
	if binary.LittleEndian.Uint32(body)&0x20 != 0 {
		return mapiAnonymousDenied
	}
	return 0
}

func mapiBindResponse(public, tenantID string) []byte {
	id := uuid.NewSHA1(uuid.NameSpaceURL, []byte(public+"/mapi/nspi/"+tenantID))
	// The first three fields of the Microsoft GUID structure are little-endian.
	response := mapiWords(0, 0)
	response = binary.LittleEndian.AppendUint32(response, binary.BigEndian.Uint32(id[:4]))
	response = binary.LittleEndian.AppendUint16(response, binary.BigEndian.Uint16(id[4:6]))
	response = binary.LittleEndian.AppendUint16(response, binary.BigEndian.Uint16(id[6:8]))
	response = append(response, id[8:]...)
	return binary.LittleEndian.AppendUint32(response, 0)
}

func mapiExecuteFrame(body []byte) (rop []byte, valid bool) {
	if len(body) < 16 {
		return nil, false
	}
	count := uint64(binary.LittleEndian.Uint32(body[4:]))
	if count > uint64(len(body)-16) {
		return nil, false
	}
	end := 8 + int(count)
	if !mapiValidAux(body[end+4:]) {
		return nil, false
	}
	return body[8:end], true
}
