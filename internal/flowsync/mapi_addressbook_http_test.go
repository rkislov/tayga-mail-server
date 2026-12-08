// SPDX-License-Identifier: Apache-2.0
package flowsync_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"math/big"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
)

func verifyNSPIHTTP(t *testing.T, run func(string, []byte, string) []byte, store storage.Driver,
	owner, peer, foreign *storage.User, ownerMID, peerMID uint32,
) {
	t.Helper()
	ctx := t.Context()
	word := binary.LittleEndian.AppendUint32
	words := func(out []byte, values ...uint32) []byte {
		for _, v := range values {
			out = word(out, v)
		}
		return out
	}
	optional := func(out []byte, values ...uint32) []byte {
		return words(append(out, 0xff), append([]uint32{uint32(len(values))}, values...)...)
	}
	stat := func(container, current uint32, delta int32) []byte {
		return words([]byte{0xff}, 0, container, current, uint32(delta), 0, 0, 1252, 0x409, 0x419)
	}
	withStat := func(container, current uint32, delta int32) []byte {
		return append(make([]byte, 4), stat(container, current, delta)...)
	}
	result := func(op string, input []byte, expected uint32) []byte {
		t.Helper()
		response := run(op, word(input, 0), "0")
		if len(response) < 12 || binary.LittleEndian.Uint32(response) != 0 || binary.LittleEndian.Uint32(response[4:]) != expected {
			t.Fatalf("%s operation status = %x, expected %08x", op, response, expected)
		}
		return response
	}
	group, err := store.SaveDirectoryGroup(ctx, &storage.DirectoryGroup{DomainID: owner.DomainID, LocalPart: "nspi-test", Name: "NSPI group"})
	if err != nil {
		t.Fatal(err)
	}

	columns := result("QueryColumns", words(nil, 0, 0x80000000), 0)
	if columns[8] != 0xff || binary.LittleEndian.Uint32(columns[9:]) < 8 {
		t.Fatalf("QueryColumns = %x", columns)
	}
	list := result("GetPropList", words(nil, 1, peerMID, 1200), 0)
	if list[8] != 0xff || !bytes.Contains(list, words(nil, 0x39fe001f)) {
		t.Fatalf("GetPropList = %x", list)
	}

	hierarchy := result("GetSpecialTable", append(words(nil, 4), 0, 0), 0)
	if hierarchy[12] != 0xff || hierarchy[17] != 0xff || binary.LittleEndian.Uint32(hierarchy[18:]) != 1 {
		t.Fatalf("GetSpecialTable hierarchy = %x", hierarchy)
	}
	cached := append(words(nil, 4), 0, 0xff)
	cached = word(cached, binary.LittleEndian.Uint32(hierarchy[13:]))
	unchanged := result("GetSpecialTable", cached, 0)
	if unchanged[17] != 0 {
		t.Fatalf("GetSpecialTable reused version = %x", unchanged)
	}
	templateAddress := result("GetSpecialTable", append(words(nil, 2), 0, 0), 0)
	if !bytes.Contains(templateAddress, []byte("SMTP\x00")) {
		t.Fatalf("GetSpecialTable SMTP = %x", templateAddress)
	}
	template := result("GetTemplateInfo", words(append(words(nil, 0x15, 6), 0), 1252, 0x409), 0)
	if !bytes.Contains(template, words(nil, 0x00010102)) || !bytes.Contains(template, []byte("Email\x00")) ||
		!bytes.Contains(template, words(nil, 3, 2, 0x3003001e, 0)) {
		t.Fatalf("GetTemplateInfo = %x", template)
	}

	query := optional(words(withStat(0, 0, 0), 0, 1), 0x39fe001f)
	first := result("QueryRows", query, 0)
	if first[8] != 0xff || binary.LittleEndian.Uint32(first[29:]) != 3 || bytes.Contains(first, mapiTestUTF16(foreign.Email)) {
		t.Fatalf("QueryRows first STAT and tenant isolation = %x", first)
	}
	cursor := binary.LittleEndian.Uint32(first[17:])
	second := result("QueryRows", optional(words(withStat(0, cursor, 0), 0, 1), 0x39fe001f), 0)
	if bytes.Equal(first, second) || bytes.Contains(second, mapiTestUTF16(foreign.Email)) {
		t.Fatalf("QueryRows cursor did not advance: %x / %x", first, second)
	}
	moved := result("UpdateStat", append(withStat(0, 0, 1), 0xff), 0)
	if moved[45] != 0xff || binary.LittleEndian.Uint32(moved[46:]) != 1 {
		t.Fatalf("UpdateStat = %x", moved)
	}

	cmp := result("CompareMIds", words(withStat(0, 0, 0), peerMID, ownerMID), 0)
	if int32(binary.LittleEndian.Uint32(cmp[8:])) >= 0 {
		t.Fatalf("CompareMIds failed Russian sort: %x", cmp)
	}
	sorted := result("ResortRestriction", optional(withStat(0, ownerMID, 0), ownerMID, peerMID), 0)
	if binary.LittleEndian.Uint32(sorted[50:]) != peerMID {
		t.Fatalf("ResortRestriction = %x", sorted)
	}

	seek := words(append(withStat(0, 0, 0), 0xff), 0x3001001f)
	seek = append(append(seek, 0xff), mapiTestUTF16(peer.DisplayName)...)
	seek = optional(append(seek, 0), 0x39fe001f)
	found := result("SeekEntries", seek, 0)
	if binary.LittleEndian.Uint32(found[17:]) != peerMID || !bytes.Contains(found, mapiTestUTF16(peer.Email)) {
		t.Fatalf("SeekEntries = %x", found)
	}

	// RES_PROPERTY with RELOP_EQ against the SMTP address, with one result column.
	match := append(withStat(0, 0, 0), 0)
	match = append(word(match, 0), 0xff, 4, 4)
	match = words(match, 0x39fe001f, 0x39fe001f)
	match = append(match, mapiTestUTF16(peer.Email)...)
	match = optional(word(append(match, 0), 10), 0x39fe001f)
	matches := result("GetMatches", match, 0)
	if matches[45] != 0xff || binary.LittleEndian.Uint32(matches[46:]) != 1 ||
		binary.LittleEndian.Uint32(matches[50:]) != peerMID || !bytes.Contains(matches, mapiTestUTF16(peer.Email)) {
		t.Fatalf("GetMatches = %x", matches)
	}

	resolve := word(append(optional(withStat(0, 0, 0), 0x39fe001f), 0xff), 3)
	for _, account := range []string{peer.Email, foreign.Email, group.Email} {
		resolve = append(resolve, mapiTestUTF16(account)...)
	}
	aliases := result("ResolveNames", resolve, 0)
	if aliases[12] != 0xff || binary.LittleEndian.Uint32(aliases[17:]) != 2 || binary.LittleEndian.Uint32(aliases[21:]) != 0 ||
		binary.LittleEndian.Uint32(aliases[25:]) != 2 || bytes.Contains(aliases, mapiTestUTF16(foreign.Email)) {
		t.Fatalf("ResolveNames = %x", aliases)
	}

	groupName := append(word([]byte{0, 0, 0, 0, 0xff}, 1), append([]byte(group.Email), 0)...)
	groupMID := binary.LittleEndian.Uint32(result("DNToMId", groupName, 0)[13:])
	entryID := append([]byte{0, 0, 0, 0}, 0xdc, 0xa7, 0x40, 0xc8, 0xc0, 0x42, 0x10, 0x1a, 0xb4, 0xb9, 0x08, 0x00, 0x2b, 0x2f, 0xe1, 0x82)
	entryID = append(words(entryID, 1, 0), []byte("/o=Tayga/ou=FlowSync/cn=Recipients/cn="+peer.ID+"\x00")...)
	link := func(flags, tag, mid uint32) []byte {
		return append(word(append(words(nil, flags, tag, mid), 0xff), 1), entryID...)
	}
	result("ModLinkAtt", link(0, 0x8009000d, groupMID), 0x80070005)
	if err := store.UpdateUserRoles(ctx, owner.ID, storage.RoleGlobalAdmin); err != nil {
		t.Fatal(err)
	}
	result("ModLinkAtt", link(0, 0x8009000d, groupMID), 0)
	result("ModLinkAtt", link(0, 0x8015000d, ownerMID), 0)
	delegate, err := store.GetMailboxDelegate(ctx, owner.ID, peer.ID)
	if err != nil || !delegate.CanSendOnBehalf {
		t.Fatalf("delegate after ModLinkAtt: %+v, %v", delegate, err)
	}
	result("ModLinkAtt", link(1, 0x8015000d, ownerMID), 0)
	if err := store.UpdateUserRoles(ctx, owner.ID, owner.Roles); err != nil {
		t.Fatal(err)
	}
	nspiGroup := func() *storage.DirectoryGroup {
		groups, err := store.ListDirectoryGroups(ctx, owner.DomainID)
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range groups {
			if g.ID == group.ID {
				return g
			}
		}
		t.Fatal("group not found")
		return nil
	}()
	if len(nspiGroup.MemberIDs) != 1 || nspiGroup.MemberIDs[0] != peer.ID {
		t.Fatalf("group after ModLinkAtt: %+v", nspiGroup)
	}
	memberList := append(withStat(0x8009000d, groupMID, 0), 0)
	binary.LittleEndian.PutUint32(memberList[5:], 1000) // SortTypeDisplayName_RO.
	memberList = append(word(memberList, 0), 0, 0)
	memberList = optional(word(memberList, 20), 0x39fe001f)
	if members := result("GetMatches", memberList, 0); !bytes.Contains(members, mapiTestUTF16(peer.Email)) {
		t.Fatalf("embedded group membership = %x", members)
	}

	const certificateTag = 0x8c6a1102
	publish := func(mid, tag uint32, cert []byte) []byte {
		input := optional(withStat(0, mid, 0))
		input = words(append(input, 0xff), 1, tag)
		input = word(append(input, 0xff), 1)
		return append(word(append(input, 0xff), uint32(len(cert))), cert...)
	}
	cert := nspiTestCertificate(t, owner.Email)
	result("ModProps", publish(peerMID, certificateTag, cert), 0x80070005)
	result("ModProps", publish(ownerMID, certificateTag, nspiTestCertificate(t, foreign.Email)), 0x80070057)
	result("ModProps", publish(ownerMID, certificateTag, cert), 0)
	certProps := result("GetProps", optional(withStat(0, ownerMID, 0), certificateTag), 0)
	if !bytes.Contains(certProps, cert) {
		t.Fatalf("certificate missing from GetProps: %x", certProps)
	}
	result("ModProps", append(optional(withStat(0, ownerMID, 0), certificateTag), 0), 0)
	erased := result("GetProps", optional(withStat(0, ownerMID, 0), certificateTag), 0x40380)
	if bytes.Contains(erased, cert) {
		t.Fatal("certificate was not removed")
	}
	const userCertificateTag = 0x3a701102
	legacy := words(nil, 0x00080001, 1, 0x00080006, 1, 0x00080020, 1)
	legacy = append(word(legacy, uint32(len(cert)+4)<<16|3), cert...)
	result("ModProps", publish(ownerMID, userCertificateTag, legacy), 0)
	if got := result("GetProps", optional(withStat(0, ownerMID, 0), userCertificateTag), 0); !bytes.Contains(got, legacy) {
		t.Fatalf("legacy certificate lost during publication: %x", got)
	}

	run("QueryRows", []byte{1, 2}, "12")
	result("QueryRows", query, 0) // Malformed traffic must not consume the sequence.
}

func nspiTestCertificate(t *testing.T, email string) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: email},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), EmailAddresses: []string{email}}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}
