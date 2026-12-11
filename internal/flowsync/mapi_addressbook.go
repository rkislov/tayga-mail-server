// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/storage"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

const (
	nspiGAL             = 0
	nspiMember          = 0x8009000d
	nspiPublicDelegates = 0x8015000d
	nspiProxyAddresses  = 0x800f101f
	nspiObjectGUID      = 0x8c6d0102
	nspiUserCert        = 0x3a701102
	nspiBookCert        = 0x8c6a1102
	nspiThumbnailPhoto  = 0x8c9e0102
)

var nspiColumns = []uint32{
	0x0fff0102, 0x3001001f, 0x3002001f, 0x3003001f, 0x39fe001f, 0x0ffe0003, 0x39000003,
	0x39ff001f, 0x8c92001f, 0x3a00001f, 0x39050003, 0x3004001f, 0x300b0102, 0xfffd0003,
	nspiMember, nspiPublicDelegates, nspiUserCert, nspiBookCert, nspiObjectGUID, nspiProxyAddresses,
}

type nspiEntry struct {
	user  *storage.User
	group *storage.DirectoryGroup
}

func (e nspiEntry) key() string {
	if e.user != nil {
		return e.user.ID
	}
	return "group:" + e.group.ID
}
func (e nspiEntry) name() string {
	if e.group != nil {
		return e.group.Name
	}
	if e.user.DisplayName != "" {
		return e.user.DisplayName
	}
	return e.user.Email
}
func (e nspiEntry) email() string {
	if e.group != nil {
		return e.group.Email
	}
	return e.user.Email
}
func (e nspiEntry) dn() string {
	return mapiRecipientPrefix + e.key()
}
func (e nspiEntry) objectGUID() []byte {
	key := e.key()
	id, err := uuid.Parse(key)
	if err != nil {
		id = uuid.NewSHA1(uuid.NameSpaceOID, []byte("tayga:mapi:directory:"+key))
	}
	return mapiGUID(nil, id)
}

func (e nspiEntry) displayType() uint32 {
	if e.group != nil {
		return 1
	}
	return 0
}

type nspiDirectory struct {
	entries []nspiEntry
	byKey   map[string]nspiEntry
	byEmail map[string]nspiEntry
	gal     bool
}

func nspiLoadDirectory(ctx context.Context, store storage.Driver, owner *storage.User) (*nspiDirectory, error) {
	gal, err := domainGALEnabled(ctx, store, owner)
	if err != nil {
		return nil, err
	}
	d := &nspiDirectory{gal: gal}
	users := []*storage.User{owner}
	if gal {
		users, err = store.ListUsersByDomain(ctx, owner.DomainID)
		if err != nil {
			return nil, err
		}
	}
	for _, user := range users {
		if mapiVisibleDirectoryUser(owner, user) {
			d.entries = append(d.entries, nspiEntry{user: user})
		}
	}
	if gal {
		groups, err := store.ListDirectoryGroups(ctx, owner.DomainID)
		if err != nil {
			return nil, err
		}
		for _, group := range groups {
			d.entries = append(d.entries, nspiEntry{group: group})
		}
	}
	d.byKey = make(map[string]nspiEntry, len(d.entries))
	d.byEmail = make(map[string]nspiEntry, len(d.entries))
	for _, entry := range d.entries {
		d.byKey[entry.key()] = entry
		d.byEmail[strings.ToLower(entry.email())] = entry
	}
	return d, nil
}

func (s *mapiDirectorySession) mid(key string) uint32 {
	if mid := s.byID[key]; mid != 0 {
		return mid
	}
	if len(s.byID) >= mapiMaxDirectoryEntries {
		return 0
	}
	if s.byID == nil {
		s.byID = make(map[string]uint32)
		s.byMID = make(map[uint32]string)
	}
	mid := 0x10 + uint32(len(s.byID))
	s.byID[key], s.byMID[mid] = mid, key
	return mid
}

func (d *nspiDirectory) exact(name string) (nspiEntry, bool) {
	name = strings.TrimSpace(name)
	if prefix, rest, ok := strings.Cut(name, ":"); ok && (strings.EqualFold(prefix, "SMTP") || strings.EqualFold(prefix, "EX")) {
		name = rest
	}
	if strings.HasPrefix(strings.ToLower(name), strings.ToLower(mapiRecipientPrefix)) {
		entry, ok := d.byKey[strings.ToLower(name[len(mapiRecipientPrefix):])]
		return entry, ok
	}
	entry, ok := d.byEmail[strings.ToLower(name)]
	return entry, ok
}

func nspiCollator(locale uint32) *collate.Collator {
	tag := language.English
	if locale&0x3ff == 0x19 {
		tag = language.Russian
	}
	return collate.New(tag, collate.IgnoreCase)
}

func nspiSort(entries []nspiEntry, locale uint32) {
	c := nspiCollator(locale)
	slices.SortFunc(entries, func(a, b nspiEntry) int {
		if v := c.CompareString(a.name(), b.name()); v != 0 {
			return v
		}
		return strings.Compare(a.key(), b.key())
	})
}

func nspiCodePageOK(page uint32) bool {
	return page == 0 || page == 1200 || page == 1252 || page == 1251 || page == 65001
}
func nspiEncoding(page uint32) uint32 {
	if page == 0 {
		return 1252
	}
	return page
}

func nspiValidateStat(stat *nspiStat, explicit, allowPropertySort bool) uint32 {
	if stat == nil {
		return mapiInvalidParameter
	}
	if !nspiCodePageOK(stat.codePage) {
		return nspiInvalidCodePage
	}
	if !explicit && stat.container != nspiGAL && !allowPropertySort {
		return nspiInvalidBookmark
	}
	switch stat.sort {
	case 0, 3:
		return 0
	case 1000, 1001:
		if allowPropertySort {
			return 0
		}
	}
	return mapiInvalidParameter
}

func (s *mapiDirectorySession) entriesFor(d *nspiDirectory, ids []uint32, locale uint32) ([]nspiEntry, uint32) {
	if ids == nil {
		entries := slices.Clone(d.entries)
		nspiSort(entries, locale)
		return entries, 0
	}
	entries := make([]nspiEntry, 0, len(ids))
	for _, mid := range ids {
		e, ok := d.byKey[s.byMID[mid]]
		if !ok {
			return nil, nspiInvalidBookmark
		}
		entries = append(entries, e)
	}
	return entries, 0
}

func (s *mapiDirectorySession) position(stat *nspiStat, entries []nspiEntry, fractional bool) (int, int, uint32) {
	base := 0
	switch stat.current {
	case 0:
	case 2:
		base = len(entries)
	case 1:
		if !fractional {
			return 0, 0, nspiInvalidBookmark
		}
		if stat.total != 0 {
			fraction := uint64(min(stat.position, stat.total)) * uint64(len(entries)) / uint64(stat.total)
			base = int(fraction)
		}
	default:
		key := s.byMID[stat.current]
		base = slices.IndexFunc(entries, func(e nspiEntry) bool { return e.key() == key })
		if base < 0 {
			return 0, 0, nspiInvalidBookmark
		}
	}
	end := int(min(max(int64(base)+int64(stat.delta), 0), int64(len(entries))))
	return end, end - base, 0
}

func (s *mapiDirectorySession) setPosition(stat *nspiStat, entries []nspiEntry, position int) uint32 {
	current := uint32(2)
	if position < len(entries) {
		current = s.mid(entries[position].key())
		if current == 0 {
			return nspiTableTooBig
		}
	}
	stat.current, stat.delta, stat.position, stat.total = current, 0, uint32(position), uint32(len(entries))
	return 0
}

func nspiTypedTag(tag uint32) uint32 {
	if uint16(tag) != 0 {
		return tag
	}
	if tag>>16 == nspiThumbnailPhoto>>16 {
		return nspiThumbnailPhoto
	}
	for _, c := range nspiColumns {
		if c>>16 == tag>>16 {
			return c
		}
	}
	return tag&0xffff0000 | 0x000a
}

func nspiColumnList(unicode, skipObjects bool) []uint32 {
	tags := make([]uint32, 0, len(nspiColumns))
	for _, tag := range nspiColumns {
		switch uint16(tag) {
		case 0x001f, 0x101f:
			if !unicode {
				tag-- // Use the corresponding String8 type, preserving the multi-value flag.
			}
		case 0x000d:
			if skipObjects {
				continue
			}
		}
		tags = append(tags, tag)
	}
	return tags
}

func nspiDefaultColumns(tags []uint32, page, flags uint32) []uint32 {
	if tags != nil {
		return tags
	}
	return nspiColumnList(page == 1200, flags&1 != 0)
}

var nspiProvider = []byte{0xdc, 0xa7, 0x40, 0xc8, 0xc0, 0x42, 0x10, 0x1a, 0xb4, 0xb9, 0x08, 0x00, 0x2b, 0x2f, 0xe1, 0x82}

func nspiPermanentID(dn string, displayType uint32) []byte {
	out := append(make([]byte, 4), nspiProvider...)
	out = append(out, mapiWords(1, displayType)...)
	return mapiASCII(out, dn)
}
func (s *mapiDirectorySession) entryID(e nspiEntry, flags uint32) []byte {
	if flags&2 == 0 {
		return nspiPermanentID(e.dn(), e.displayType())
	}
	mid := s.mid(e.key())
	if mid == 0 {
		return nil
	}
	return append(mapiGUID([]byte{0x87, 0, 0, 0}, s.guid), mapiWords(1, e.displayType(), mid)...)
}

func (s *mapiDirectorySession) entryIDTarget(d *nspiDirectory, wire []byte) (nspiEntry, bool) {
	if len(wire) < 28 || wire[1] != 0 || wire[2] != 0 || wire[3] != 0 || binary.LittleEndian.Uint32(wire[20:]) != 1 {
		return nspiEntry{}, false
	}
	switch wire[0] {
	case 0x87:
		if len(wire) != 32 || s.guid == uuid.Nil || !bytes.Equal(wire[4:20], mapiGUID(nil, s.guid)) {
			return nspiEntry{}, false
		}
		e, ok := d.byKey[s.byMID[binary.LittleEndian.Uint32(wire[28:])]]
		return e, ok
	case 0:
		if !bytes.Equal(wire[4:20], nspiProvider) {
			return nspiEntry{}, false
		}
		dn, tail, ok := bytes.Cut(wire[28:], []byte{0})
		if !ok || len(tail) != 0 {
			return nspiEntry{}, false
		}
		return d.exact(string(dn))
	}
	return nspiEntry{}, false
}

func (s *mapiDirectorySession) value(ctx context.Context, store storage.Driver, entry nspiEntry, tag, page, flags uint32) []byte {
	if entry.user == nil && entry.group == nil {
		return nil
	}
	var text string
	switch tag >> 16 {
	case 0x3001, 0x39ff, 0x8c92:
		text = entry.name()
	case 0x3002:
		text = "EX"
	case 0x3003:
		text = entry.dn()
	case 0x39fe:
		text = entry.email()
	case 0x3a00:
		text, _, _ = strings.Cut(entry.email(), "@")
	case 0x3004:
		if entry.group != nil {
			text = entry.group.Description
		} else {
			return nil
		}
	default:
		switch tag {
		case 0x0fff0102:
			if id := s.entryID(entry, flags); id != nil {
				return nspiBinary(id)
			}
		case 0x0ffe0003:
			if entry.group != nil {
				return mapiWords(8)
			}
			return mapiWords(6)
		case 0x39000003, 0x39050003:
			return mapiWords(entry.displayType())
		case 0xfffd0003:
			return mapiWords(nspiGAL)
		case 0x300b0102:
			return nspiBinary(mapiASCII(nil, "EX:"+strings.ToUpper(entry.dn())))
		case nspiObjectGUID:
			return nspiBinary(entry.objectGUID())
		case nspiThumbnailPhoto:
			if entry.user != nil {
				if raw := exchangeThumbnail(ctx, store, entry.user.ID); raw != nil {
					return nspiBinary(raw)
				}
			}
		case nspiProxyAddresses, nspiProxyAddresses - 1:
			return nspiProxyAddressValues(ctx, store, entry, page, uint16(tag)&^0x1000)
		case nspiMember:
			if entry.group != nil {
				return mapiWords(0)
			}
		case nspiPublicDelegates:
			if entry.user != nil {
				return mapiWords(0)
			}
		case nspiUserCert, nspiBookCert:
			if entry.user != nil {
				if st, ok := store.(nspiCertificateStore); ok {
					value, err := st.MAPIDirectoryCertificate(ctx, entry.user.ID, tag)
					if err == nil {
						return value
					}
				}
			}
		}
		return nil
	}
	return nspiString(text, uint16(tag), page)
}

func nspiProxyAddressValues(ctx context.Context, store storage.Driver, entry nspiEntry, page uint32, format uint16) []byte {
	primary := entry.email()
	addresses := []string{"SMTP:" + primary, "X500:" + entry.dn()}
	if entry.user != nil {
		aliases, err := store.ListAliases(ctx, entry.user.ID)
		if err != nil {
			return nil
		}
		seen := map[string]bool{strings.ToLower(primary): true}
		for _, alias := range aliases {
			key := strings.ToLower(alias.Email)
			if !seen[key] {
				addresses = append(addresses, "smtp:"+alias.Email)
				seen[key] = true
			}
		}
	}
	wire := binary.LittleEndian.AppendUint32([]byte{0xff}, uint32(len(addresses)))
	for _, address := range addresses {
		value := nspiString(address, format, page)
		if value == nil || len(wire)+len(value) > nspiMaxResponse {
			return nil
		}
		wire = append(wire, value...)
	}
	return wire
}

func (s *mapiDirectorySession) row(ctx context.Context, store storage.Driver, entry nspiEntry, tags []uint32, page, flags uint32) []byte {
	values := make([][]byte, len(tags))
	rowFlag := byte(0)
	for i, tag := range tags {
		values[i] = s.value(ctx, store, entry, nspiTypedTag(tag), page, flags)
		if values[i] == nil {
			rowFlag = 1
		}
	}
	out := []byte{rowFlag}
	for i, tag := range tags {
		if uint16(tag) == 0 {
			kind := uint16(nspiTypedTag(tag))
			if values[i] == nil {
				kind = 0x000a
			}
			out = binary.LittleEndian.AppendUint16(out, kind)
		}
		if rowFlag != 0 {
			if values[i] == nil {
				out = binary.LittleEndian.AppendUint32(append(out, 0x0a), mapiNotFound)
				continue
			}
			out = append(out, 0)
		}
		out = append(out, values[i]...)
	}
	return out
}

func (s *mapiDirectorySession) rows(ctx context.Context, store storage.Driver, entries []nspiEntry, tags []uint32, page, flags uint32) [][]byte {
	rows := make([][]byte, 0, len(entries))
	budget := nspiMaxResponse
	for _, entry := range entries {
		row := s.row(ctx, store, entry, tags, page, flags)
		if len(row) > budget {
			break
		}
		rows = append(rows, row)
		budget -= len(row)
	}
	return rows
}

func nspiStoreStatus(err error) uint32 {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, storage.ErrUnauthorized), errors.Is(err, storage.ErrDirectoryManaged):
		return mapiAccessDenied
	case errors.Is(err, storage.ErrNotFound):
		return mapiNotFound
	default:
		return mapiCallFailed
	}
}
