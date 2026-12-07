// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.

package flowsync

import (
	"context"
	"encoding/binary"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/storage"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
)

const mapiMaxDirectoryEntries = 1024

type mapiDirectorySession struct {
	byID  map[string]uint32
	byMID map[uint32]string
}

type mapiDirectoryQuery struct {
	mid, codePage, flags uint32
	tags                 []uint32
}

func mapiDirectoryNames(body []byte) ([]string, bool) {
	r := mapiReader{data: body}
	r.take(4)
	count := 0
	if r.number(1) != 0 {
		count = int(r.number(4))
	}
	if r.bad || count > 128 {
		return nil, false
	}
	names := make([]string, count)
	for i := range names {
		names[i] = r.ascii(1024)
	}
	return names, !r.bad && mapiValidAux(r.data)
}

func mapiDirectoryProperties(body []byte) (mapiDirectoryQuery, bool) {
	r := mapiReader{data: body}
	query := mapiDirectoryQuery{flags: uint32(r.number(4)), codePage: 1252}
	if r.number(1) != 0 {
		if state := r.take(36); !r.bad {
			query.mid = binary.LittleEndian.Uint32(state[8:])
			query.codePage = binary.LittleEndian.Uint32(state[24:])
		}
	}
	if r.number(1) != 0 {
		count := r.number(4)
		if count > mapiMaxColumns {
			return query, false
		}
		query.tags = mapiReadTags(&r, int(count))
	} else {
		query.tags = []uint32{0x0fff0102, 0x3001001f, 0x3002001f, 0x3003001f, 0x39fe001f, 0x0ffe0003, 0x39000003}
	}
	switch query.codePage {
	case 1200, 1251, 1252, 65001:
	default:
		query.codePage = 1252
	}
	return query, !r.bad && mapiValidAux(r.data)
}

func (s *mapiDirectorySession) resolve(ctx context.Context, store storage.Driver, user *storage.User, names []string) []byte {
	gal, err := domainGALEnabled(ctx, store, user)
	if err != nil {
		return mapiWords(mapiCallFailed, 0)
	}
	targets := make([]string, len(names))
	for i, name := range names {
		target, err := mapiFindDirectoryUser(ctx, store, user, name, gal)
		if err != nil && !errors.Is(err, storage.ErrNotFound) {
			return mapiWords(mapiCallFailed, 0)
		}
		if target != nil {
			targets[i] = target.ID
		}
	}
	pending := make(map[string]bool)
	for _, id := range targets {
		if id != "" && s.byID[id] == 0 {
			pending[id] = true
		}
	}
	if len(s.byID)+len(pending) > mapiMaxDirectoryEntries {
		return mapiWords(mapiCallFailed, 0)
	}
	if s.byID == nil {
		s.byID = make(map[string]uint32)
		s.byMID = make(map[uint32]string)
	}
	out := binary.LittleEndian.AppendUint32(append(mapiWords(0, 0), 0xff), uint32(len(targets)))
	for _, id := range targets {
		mid := s.byID[id]
		if id != "" && mid == 0 {
			mid = 0x10 + uint32(len(s.byID))
			s.byID[id] = mid
			s.byMID[mid] = id
		}
		out = binary.LittleEndian.AppendUint32(out, mid)
	}
	return binary.LittleEndian.AppendUint32(out, 0)
}

func mapiFindDirectoryUser(ctx context.Context, store storage.Driver, owner *storage.User, name string, gal bool) (*storage.User, error) {
	if mapiOwnDN(owner, name) {
		return owner, nil
	}
	if !gal {
		return nil, nil
	}
	var target *storage.User
	var err error
	if id, ok := strings.CutPrefix(strings.ToLower(name), strings.ToLower(mapiRecipientPrefix)); ok {
		if _, parseErr := uuid.Parse(id); parseErr == nil {
			target, err = store.GetUserByID(ctx, id)
		}
	} else if strings.ContainsRune(name, '@') {
		target, err = store.GetUserByEmail(ctx, name)
	}
	if !mapiVisibleDirectoryUser(owner, target) {
		return nil, err
	}
	return target, err
}

func mapiVisibleDirectoryUser(owner, target *storage.User) bool {
	return target != nil && target.Enabled && target.AuthSource != "resource" &&
		target.DomainID == owner.DomainID && target.TenantID == owner.TenantID
}

func (s *mapiDirectorySession) properties(ctx context.Context, store storage.Driver, owner *storage.User, query mapiDirectoryQuery) []byte {
	id := s.byMID[query.mid]
	var target *storage.User
	switch id {
	case "":
	case owner.ID:
		target = owner
	default:
		gal, err := domainGALEnabled(ctx, store, owner)
		if err != nil {
			return mapiWords(mapiCallFailed, 0)
		}
		if gal {
			target, err = store.GetUserByID(ctx, id)
			if err != nil && !errors.Is(err, storage.ErrNotFound) {
				return mapiWords(mapiCallFailed, 0)
			}
		}
	}
	if !mapiVisibleDirectoryUser(owner, target) {
		return append(append(mapiWords(0, mapiNotFound, query.codePage), 0), 0, 0, 0, 0)
	}
	out := binary.LittleEndian.AppendUint32(append(mapiWords(0, 0, query.codePage), 0xff), uint32(len(query.tags)))
	warnings := false
	for _, tag := range query.tags {
		kind := uint16(tag)
		value := mapiDirectoryValue(target, tag, query)
		if value == nil {
			warnings = true
			out = append(out, mapiWords(tag&0xffff0000|0x000a, mapiNotFound)...)
			continue
		}
		out = binary.LittleEndian.AppendUint32(out, tag)
		if kind == 0x1e || kind == 0x1f || kind == 0x0102 {
			out = append(out, 0xff)
		}
		out = append(out, value...)
	}
	if warnings {
		binary.LittleEndian.PutUint32(out[4:], 0x00040380) // ErrorsReturned.
	}
	return binary.LittleEndian.AppendUint32(out, 0)
}

func mapiDirectoryValue(user *storage.User, tag uint32, query mapiDirectoryQuery) []byte {
	display := user.DisplayName
	if display == "" {
		display = user.Email
	}
	var value string
	switch tag >> 16 {
	case 0x3001, 0x39ff:
		value = display
	case 0x3002:
		value = "EX"
	case 0x3003:
		value = mapiRecipientPrefix + user.ID
	case 0x39fe:
		value = user.Email
	default:
		switch tag {
		case 0x0ffe0003:
			return mapiWords(6) // MAPI_MAILUSER.
		case 0x39000003:
			return mapiWords(0) // DT_MAILUSER.
		case 0x0fff0102:
			if query.flags&2 == 0 {
				return mapiPermanentDirectoryID(user)
			}
		}
		return nil
	}
	value = mapiLimitText(value)
	switch uint16(tag) {
	case 0x1f:
		return mapiUnicode(nil, value)
	case 0x1e:
		switch query.codePage {
		case 1251, 1252:
			codePage := charmap.Windows1252
			if query.codePage == 1251 {
				codePage = charmap.Windows1251
			}
			encoded, err := encoding.ReplaceUnsupported(codePage.NewEncoder()).String(strings.ReplaceAll(value, "\x00", ""))
			if err == nil {
				return append([]byte(encoded), 0)
			}
		case 65001:
			return append([]byte(strings.ReplaceAll(value, "\x00", "")), 0)
		}
	}
	return nil
}

func mapiPermanentDirectoryID(user *storage.User) []byte {
	// MUIDEMSAB, version 1, DT_MAILUSER, then the distinguished name.
	out := append(make([]byte, 4), 0xdc, 0xa7, 0x40, 0xc8, 0xc0, 0x42, 0x10, 0x1a, 0xb4, 0xb9, 0x08, 0x00, 0x2b, 0x2f, 0xe1, 0x82)
	out = append(out, mapiWords(1, 0)...)
	out = mapiASCII(out, mapiRecipientPrefix+user.ID)
	return append(binary.LittleEndian.AppendUint32(nil, uint32(len(out))), out...)
}
