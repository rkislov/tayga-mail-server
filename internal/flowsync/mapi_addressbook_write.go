// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"crypto/x509"
	"encoding/asn1"
	"encoding/binary"
	"slices"
	"strings"

	"github.com/smallstep/pkcs7"
	"github.com/tayga/tms/internal/storage"
)

type nspiCertificateStore interface {
	MAPIDirectoryCertificate(context.Context, string, uint32) ([]byte, error)
	SetMAPIDirectoryCertificates(context.Context, string, map[uint32][]byte) error
}

type nspiDelegateStore interface {
	SetMAPIPublicDelegates(context.Context, *storage.User, []string, bool) error
}

func (s *mapiDirectorySession) modifyProperties(ctx context.Context, store storage.Driver, owner *storage.User, d *nspiDirectory, q nspiRequest) uint32 {
	if q.stat == nil || q.tags == nil {
		return mapiInvalidParameter
	}
	if !nspiCodePageOK(q.stat.codePage) || q.stat.codePage == 1200 {
		return nspiInvalidCodePage
	}
	target, ok := d.byKey[s.byMID[q.stat.current]]
	if !ok {
		return mapiInvalidParameter
	}
	if target.user == nil {
		return nspiInvalidObject
	}
	if target.user.ID != owner.ID {
		return mapiAccessDenied
	}
	properties := make(map[uint32][]byte)
	for _, tag := range q.tags {
		if tag != nspiUserCert && tag != nspiBookCert {
			return mapiAccessDenied
		}
		properties[tag] = nil
	}
	for _, prop := range q.properties {
		if prop.tag != nspiUserCert && prop.tag != nspiBookCert {
			return mapiAccessDenied
		}
		value, valid := nspiNormalizeCertificateValue(prop, owner.Email)
		if !valid {
			return mapiInvalidParameter
		}
		properties[prop.tag] = value
	}
	st, ok := store.(nspiCertificateStore)
	if !ok {
		return mapiCallFailed
	}
	return nspiStoreStatus(st.SetMAPIDirectoryCertificates(ctx, owner.ID, properties))
}

func nspiNormalizeCertificateValue(prop nspiTaggedValue, email string) ([]byte, bool) {
	if len(prop.value) > 64<<10 {
		return nil, false
	}
	r := mapiReader{data: prop.value}
	if r.number(1) == 0 {
		return nil, !r.bad && len(r.data) == 0
	}
	count := r.number(4)
	if count > 16 {
		return nil, false
	}
	out := binary.LittleEndian.AppendUint32([]byte{0xff}, uint32(count))
	for range count {
		if r.number(1) == 0 {
			return nil, false
		}
		der := r.take(int(r.number(4)))
		if r.bad || len(der) == 0 {
			return nil, false
		}
		if prop.tag == nspiBookCert {
			cert, err := x509.ParseCertificate(der)
			if err != nil || !nspiCertificateMatches(cert, email) {
				return nil, false
			}
		} else if der[0] == 0x30 {
			signed, err := pkcs7.Parse(der)
			if err != nil || !nspiCertificateMatches(signed.GetOnlySigner(), email) || signed.Verify() != nil {
				return nil, false
			}
		} else if !nspiLegacyCertificateMatches(der, email) {
			return nil, false
		}
		out = append(out, nspiBinary(der)...)
	}
	if count == 0 {
		return nil, !r.bad && len(r.data) == 0
	}
	return out, !r.bad && len(r.data) == 0
}

// MS-OXOABK 2.2.4.36 encodes legacy settings as little-endian tag/length/
// value records. Validate the public end-entity certificates before publishing.
func nspiLegacyCertificateMatches(data []byte, email string) bool {
	r := mapiReader{data: data}
	seen := map[uint64]bool{}
	encryptionCert := false
	for len(r.data) != 0 && !r.bad {
		tag := r.number(2)
		length := int(r.number(2))
		field := r.take(length - 4)
		switch tag {
		case 1, 6, 0x20, 3, 8:
			if seen[tag] {
				return false
			}
			seen[tag] = true
		}
		switch tag {
		case 1, 6:
			if len(field) != 4 || binary.LittleEndian.Uint32(field) != 1 {
				return false
			}
		case 0x20:
			if len(field) != 4 {
				return false
			}
		case 3, 8:
			cert, err := x509.ParseCertificate(field)
			if err != nil || !nspiCertificateMatches(cert, email) {
				return false
			}
			encryptionCert = encryptionCert || tag == 3
		case 4:
			if _, err := x509.ParseCertificate(field); err != nil {
				return false
			}
		}
	}
	return !r.bad && seen[1] && seen[6] && seen[0x20] && encryptionCert
}

func nspiCertificateMatches(cert *x509.Certificate, email string) bool {
	if cert == nil || cert.Version != 3 || cert.IsCA {
		return false
	}
	if slices.ContainsFunc(cert.EmailAddresses, func(mail string) bool { return strings.EqualFold(email, mail) }) {
		return true
	}
	if len(cert.EmailAddresses) != 0 {
		return false
	}
	emailOID := asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 1}
	for _, attr := range cert.Subject.Names {
		if mail, ok := attr.Value.(string); ok && attr.Type.Equal(emailOID) && strings.EqualFold(email, mail) {
			return true
		}
	}
	return false
}

func (s *mapiDirectorySession) modifyLinks(ctx context.Context, store storage.Driver, owner *storage.User, d *nspiDirectory, q nspiRequest) uint32 {
	if q.tag != nspiMember && q.tag != nspiPublicDelegates {
		return mapiNotFound
	}
	target, ok := d.byKey[s.byMID[q.mid]]
	if !ok || q.entryIDs == nil {
		return mapiInvalidParameter
	}
	switch q.tag {
	case nspiMember:
		if target.group == nil || !nspiCanManageGroup(ctx, store, owner, target.group) {
			return mapiAccessDenied
		}
	case nspiPublicDelegates:
		if target.user == nil || target.user.ID != owner.ID {
			return mapiAccessDenied
		}
	}
	ids := make([]string, 0, len(q.entryIDs))
	seen := make(map[string]bool)
	for _, wire := range q.entryIDs {
		entry, ok := s.entryIDTarget(d, wire)
		if !ok || entry.user == nil || q.tag == nspiPublicDelegates && entry.user.ID == owner.ID {
			return mapiAccessDenied
		}
		if !seen[entry.user.ID] {
			ids = append(ids, entry.user.ID)
			seen[entry.user.ID] = true
		}
	}
	add := q.flags&1 == 0
	if q.tag == nspiPublicDelegates {
		st, ok := store.(nspiDelegateStore)
		if !ok {
			return mapiCallFailed
		}
		return nspiStoreStatus(st.SetMAPIPublicDelegates(ctx, owner, ids, add))
	}
	group := *target.group
	group.MemberIDs = slices.Clone(group.MemberIDs)
	if add {
		for _, id := range ids {
			if !slices.Contains(group.MemberIDs, id) {
				group.MemberIDs = append(group.MemberIDs, id)
			}
		}
	} else {
		group.MemberIDs = slices.DeleteFunc(group.MemberIDs, func(id string) bool { return seen[id] })
	}
	if slices.Equal(group.MemberIDs, target.group.MemberIDs) {
		return 0
	}
	_, err := store.SaveDirectoryGroup(ctx, &group)
	return nspiStoreStatus(err)
}

func nspiCanManageGroup(ctx context.Context, store storage.Driver, owner *storage.User, group *storage.DirectoryGroup) bool {
	if owner.DomainID != group.DomainID {
		return false
	}
	if storage.IsGlobalAdmin(owner.Roles) {
		return true
	}
	allowed, err := store.UserAdministersDomain(ctx, owner.ID, group.DomainID)
	return storage.IsDomainAdmin(owner.Roles) && err == nil && allowed
}

func (s *mapiDirectorySession) propertyEntries(ctx context.Context, store storage.Driver, owner *storage.User, d *nspiDirectory, stat *nspiStat, named bool) ([]nspiEntry, uint32) {
	if named {
		return nil, mapiNotSupported
	}
	entry, ok := d.byKey[s.byMID[stat.current]]
	if !ok {
		return nil, mapiCallFailed
	}
	var keys []string
	switch stat.container {
	case nspiMember:
		if entry.group == nil {
			return nil, mapiNotSupported
		}
		if stat.sort == 1001 {
			if !nspiCanManageGroup(ctx, store, owner, entry.group) {
				return nil, mapiNotSupported
			}
			source, err := store.GetDirectorySource(ctx, entry.group.DomainID)
			if err != nil {
				return nil, mapiCallFailed
			}
			if source.Mode != "manual" {
				return nil, mapiNotSupported
			}
		}
		keys = slices.Clone(entry.group.MemberIDs)
		for _, candidate := range d.entries {
			if candidate.group != nil && candidate.group.ParentID == entry.group.ID {
				keys = append(keys, candidate.key())
			}
		}
	case nspiPublicDelegates:
		if entry.user == nil {
			return nil, mapiNotSupported
		}
		if stat.sort == 1001 && entry.user.ID != owner.ID {
			return nil, mapiNotSupported
		}
		delegates, err := store.ListMailboxDelegates(ctx, entry.user.ID)
		if err != nil {
			return nil, mapiCallFailed
		}
		for _, delegate := range delegates {
			if delegate.CanSendOnBehalf {
				keys = append(keys, delegate.DelegateID)
			}
		}
	default:
		return nil, mapiNotSupported
	}
	out := make([]nspiEntry, 0, len(keys))
	for _, key := range keys {
		if candidate, ok := d.byKey[key]; ok {
			out = append(out, candidate)
		}
	}
	nspiSort(out, stat.sortLocale)
	return out, 0
}
