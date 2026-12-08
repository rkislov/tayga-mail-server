// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.

package flowsync

import (
	"context"
	"encoding/binary"
	"strings"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/storage"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
)

const mapiMaxDirectoryEntries = 16384

type mapiDirectorySession struct {
	guid  uuid.UUID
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
	directory, err := nspiLoadDirectory(ctx, store, user)
	if err != nil {
		return mapiWords(0, mapiCallFailed, 0, 0)
	}
	ids := make([]uint32, len(names))
	for i, name := range names {
		if entry, ok := directory.exact(name); ok {
			ids[i] = s.mid(entry.key())
			if ids[i] == 0 {
				return nspiAppendAux(append(mapiWords(0, nspiTableTooBig), 0))
			}
		}
	}
	return nspiAppendAux(nspiAppendOptionalUint32s(mapiWords(0, 0), ids))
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

func mapiDirectoryRecipientAddress(ctx context.Context, store storage.Driver, owner *storage.User, name string, gal bool) (string, error) {
	if id, group := strings.CutPrefix(strings.ToLower(name), strings.ToLower(mapiRecipientPrefix)+"group:"); gal && group {
		groups, err := store.ListDirectoryGroups(ctx, owner.DomainID)
		if err != nil {
			return "", err
		}
		for _, group := range groups {
			if group.ID == id {
				return group.Email, nil
			}
		}
		return "", storage.ErrNotFound
	}
	user, err := mapiFindDirectoryUser(ctx, store, owner, name, gal)
	if user == nil {
		return "", err
	}
	return user.Email, err
}

func (s *mapiDirectorySession) properties(ctx context.Context, store storage.Driver, owner *storage.User, query mapiDirectoryQuery) (response []byte) {
	read := startMAPIPropertyRead(ctx, "GetProps", "directory_entry", query.tags)
	var code uint32
	if read != nil {
		read.CodePage = query.codePage
		defer func() { read.finish(code, len(response)) }()
	}
	absent := func(status uint32) []byte {
		code = status
		return nspiAppendAux(append(mapiWords(0, status, query.codePage), 0))
	}
	d, err := nspiLoadDirectory(ctx, store, owner)
	if err != nil {
		return absent(mapiCallFailed)
	}
	entry, ok := d.byKey[s.byMID[query.mid]]
	if !ok {
		return absent(mapiNotFound)
	}
	props := make([]nspiTaggedValue, 0, len(query.tags))
	if read != nil {
		if entry.group != nil {
			read.Object = "directory_group"
		} else {
			read.Object = "directory_user"
		}
	}
	for i, tag := range query.tags {
		tag = nspiTypedTag(tag)
		if value := s.value(ctx, store, entry, tag, query.codePage, query.flags); value != nil {
			props = append(props, nspiTaggedValue{tag, value})
			read.property(i, 0, len(value))
		} else {
			props = append(props, nspiTaggedValue{tag&0xffff0000 | 0xa, mapiWords(mapiNotFound)})
			read.property(i, mapiNotFound, 0)
			code = nspiErrorsReturned
		}
	}
	return nspiAppendAux(nspiAppendTaggedValues(append(mapiWords(0, code, query.codePage), 0xff), props))
}

func mapiDirectoryString(value string, codePage uint32) []byte {
	value = strings.ReplaceAll(value, "\x00", "")
	switch codePage {
	case 1251, 1252:
		cp := charmap.Windows1252
		if codePage == 1251 {
			cp = charmap.Windows1251
		}
		out, err := encoding.ReplaceUnsupported(cp.NewEncoder()).String(value)
		if err == nil {
			return append([]byte(out), 0)
		}
	case 65001:
		return append([]byte(value), 0)
	}
	return nil
}
