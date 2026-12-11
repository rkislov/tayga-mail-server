// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"

	"github.com/tayga/tms/internal/storage"
)

type nspiRequest struct {
	flags, mid, otherMID, count, codePage, locale, version, tag uint32
	hasVersion, wantDelta, hasNamedProperty                     bool
	stat                                                        *nspiStat
	tags, mids                                                  []uint32
	names                                                       []string
	entryIDs                                                    [][]byte
	properties                                                  []nspiTaggedValue
	target                                                      nspiTaggedValue
	filter                                                      *nspiRestriction
}

func nspiRequestType(operation string) bool {
	switch operation {
	case "CompareMIds", "GetMatches", "GetPropList", "GetSpecialTable", "GetTemplateInfo",
		"ModLinkAtt", "ModProps", "QueryRows", "QueryColumns", "ResolveNames", "ResortRestriction",
		"SeekEntries", "UpdateStat":
		return true
	}
	return false
}

func nspiReadRequest(operation string, body []byte) (nspiRequest, bool) {
	request, valid := nspiParseRequest(operation, body, false)
	if !valid && operation == "GetMatches" {
		return nspiParseRequest(operation, body, true)
	}
	return request, valid
}

func nspiParseRequest(operation string, body []byte, taggedAddressBookValues bool) (nspiRequest, bool) {
	r := mapiReader{data: body}
	q := nspiRequest{}
	switch operation {
	case "CompareMIds":
		r.take(4)
		q.stat = nspiReadStat(&r)
		q.mid, q.otherMID = uint32(r.number(4)), uint32(r.number(4))
	case "GetMatches":
		r.take(4)
		q.stat = nspiReadStat(&r)
		q.mids = nspiReadOptionalUint32s(&r, mapiMaxDirectoryEntries)
		r.take(4)
		if r.number(1) != 0 {
			budget := nspiMaxRestrictionNodes
			q.filter = nspiReadRestriction(&r, &budget, 0, taggedAddressBookValues)
		}
		q.hasNamedProperty = r.number(1) != 0
		if q.hasNamedProperty {
			r.take(20)
		}
		q.count = uint32(r.number(4))
		q.tags = nspiReadOptionalUint32s(&r, mapiMaxColumns)
	case "GetPropList":
		q.flags, q.mid, q.codePage = uint32(r.number(4)), uint32(r.number(4)), uint32(r.number(4))
	case "GetSpecialTable":
		q.flags = uint32(r.number(4))
		q.stat = nspiReadStat(&r)
		q.hasVersion = r.number(1) != 0
		if q.hasVersion {
			q.version = uint32(r.number(4))
		}
	case "GetTemplateInfo":
		q.flags, q.mid = uint32(r.number(4)), uint32(r.number(4))
		if r.number(1) != 0 {
			q.names = []string{r.ascii(1024)}
		}
		q.codePage, q.locale = uint32(r.number(4)), uint32(r.number(4))
	case "ModLinkAtt":
		q.flags, q.tag, q.mid = uint32(r.number(4)), uint32(r.number(4)), uint32(r.number(4))
		if r.number(1) != 0 {
			count := r.number(4)
			if count > nspiMaxRows {
				return q, false
			}
			q.entryIDs = make([][]byte, int(count))
			for i := range q.entryIDs {
				size := 28
				switch {
				case len(r.data) == 0:
					return q, false
				case r.data[0] == 0x87:
					size = 32
				case r.data[0] != 0:
					return q, false
				}
				start := r.data
				r.take(size)
				if size == 28 {
					r.ascii(1024)
				}
				q.entryIDs[i] = start[:len(start)-len(r.data)]
			}
		}
	case "ModProps":
		r.take(4)
		q.stat = nspiReadStat(&r)
		q.tags = nspiReadOptionalUint32s(&r, mapiMaxColumns)
		if r.number(1) != 0 {
			count := r.number(4)
			if count > mapiMaxColumns {
				return q, false
			}
			q.properties = make([]nspiTaggedValue, int(count))
			for i := range q.properties {
				q.properties[i] = nspiReadTaggedValue(&r)
			}
		}
	case "QueryRows":
		q.flags = uint32(r.number(4))
		q.stat = nspiReadStat(&r)
		q.mids = nspiReadUint32s(&r, mapiMaxDirectoryEntries)
		if len(q.mids) == 0 {
			q.mids = nil
		}
		q.count = uint32(r.number(4))
		q.tags = nspiReadOptionalUint32s(&r, mapiMaxColumns)
	case "QueryColumns":
		r.take(4)
		q.flags = uint32(r.number(4))
	case "ResolveNames":
		r.take(4)
		q.stat = nspiReadStat(&r)
		q.tags = nspiReadOptionalUint32s(&r, mapiMaxColumns)
		if r.number(1) != 0 {
			count := r.number(4)
			if count > nspiMaxRows {
				return q, false
			}
			q.names = make([]string, int(count))
			for i := range q.names {
				q.names[i] = nspiReadUnicode(&r)
			}
		}
	case "ResortRestriction":
		r.take(4)
		q.stat = nspiReadStat(&r)
		q.mids = nspiReadOptionalUint32s(&r, mapiMaxDirectoryEntries)
	case "SeekEntries":
		r.take(4)
		q.stat = nspiReadStat(&r)
		if r.number(1) != 0 {
			q.target = nspiReadTaggedValue(&r)
		}
		q.mids = nspiReadOptionalUint32s(&r, mapiMaxDirectoryEntries)
		q.tags = nspiReadOptionalUint32s(&r, mapiMaxColumns)
	case "UpdateStat":
		r.take(4)
		q.stat = nspiReadStat(&r)
		q.wantDelta = r.number(1) != 0
	default:
		return q, false
	}
	return q, !r.bad && mapiValidAux(r.data)
}

func nspiWireError(operation string, status, page uint32) []byte {
	out := mapiWords(0, status)
	// Every operation-level error uses its normal response body. The separate
	// StatusCode-only shape is for a transport/protocol failure.
	switch operation {
	case "CompareMIds":
		out = append(out, mapiWords(0)...)
	case "GetPropList", "QueryColumns", "GetTemplateInfo":
		if operation == "GetTemplateInfo" {
			out = append(out, mapiWords(page)...)
		}
		out = append(out, 0)
	case "GetSpecialTable", "ResolveNames":
		out = append(out, mapiWords(page)...)
		out = append(out, 0, 0)
	case "QueryRows", "SeekEntries", "ResortRestriction", "UpdateStat":
		out = append(out, 0, 0)
	case "GetMatches":
		out = append(out, 0, 0, 0)
	}
	return nspiAppendAux(out)
}

func (h *mapiHTTP) runNSPI(ctx context.Context, session *mapiSession, operation string, owner *storage.User, q nspiRequest) []byte {
	s := &session.directory
	page := nspiEncoding(q.codePage)
	if q.stat != nil {
		page = nspiEncoding(q.stat.codePage)
	}
	fail := func(status uint32) []byte { return nspiWireError(operation, status, page) }
	switch operation {
	case "QueryColumns":
		tags := append(nspiColumnList(q.flags&0x80000000 != 0, false), nspiThumbnailPhoto)
		return nspiAppendAux(nspiAppendOptionalUint32s(mapiWords(0, 0), tags))
	case "GetTemplateInfo":
		return nspiTemplateInfo(q)
	}
	d, err := nspiLoadDirectory(ctx, h.store, owner)
	if err != nil {
		return fail(mapiCallFailed)
	}
	switch operation {
	case "GetSpecialTable":
		return nspiSpecialTable(q, d)
	case "ModLinkAtt":
		return fail(s.modifyLinks(ctx, h.store, owner, d, q))
	case "ModProps":
		return fail(s.modifyProperties(ctx, h.store, owner, d, q))
	case "GetPropList":
		if !nspiCodePageOK(q.codePage) {
			return fail(nspiInvalidCodePage)
		}
		entry, ok := d.byKey[s.byMID[q.mid]]
		if !ok {
			return fail(mapiNotFound)
		}
		tags := append(nspiColumnList(page == 1200, q.flags&1 != 0), nspiThumbnailPhoto)
		tags = filterNSPITags(tags, func(tag uint32) bool { return s.value(ctx, h.store, entry, tag, page, q.flags) != nil })
		return nspiAppendAux(nspiAppendOptionalUint32s(mapiWords(0, 0), tags))
	}
	propertyTable := operation == "GetMatches" && q.filter == nil
	if status := nspiValidateStat(q.stat, q.mids != nil, propertyTable); status != 0 {
		return fail(status)
	}
	return s.tableRequest(ctx, h.store, owner, d, operation, q, page)
}

func filterNSPITags(tags []uint32, keep func(uint32) bool) []uint32 {
	out := make([]uint32, 0, len(tags))
	for _, tag := range tags {
		if keep(tag) {
			out = append(out, tag)
		}
	}
	return out
}
