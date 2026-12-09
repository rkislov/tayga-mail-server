// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/tayga/tms/internal/storage"
)

type ewsIndexedItemPage struct {
	start, end, next int
	last             bool
}

func parseEWSIndexedItemPage(view *protocolNode, total int) (ewsIndexedItemPage, bool) {
	if view == nil {
		return ewsIndexedItemPage{end: total, next: total, last: true}, true
	}
	offset, offsetErr := strconv.Atoi(nodeAttr(view, "Offset"))
	limit, limitErr := strconv.Atoi(nodeAttr(view, "MaxEntriesReturned"))
	base := nodeAttr(view, "BasePoint")
	if offsetErr != nil || limitErr != nil || offset < 0 || limit < 1 || (base != "Beginning" && base != "End") {
		return ewsIndexedItemPage{}, false
	}
	limit = min(limit, 512)
	if base == "End" {
		end := max(0, total-offset)
		start := max(0, end-limit)
		return ewsIndexedItemPage{start, end, offset + (end - start), start == 0}, true
	}
	start := min(offset, total)
	end := start + min(limit, total-start)
	return ewsIndexedItemPage{start, end, end, end == total}, true
}

func (page ewsIndexedItemPage) attributes(total int) string {
	return fmt.Sprintf(`TotalItemsInView="%d" IndexedPagingOffset="%d" IncludesLastItemInRange="%t"`, total, page.next, page.last)
}

func (h *ewsHandler) mailQueryDate(field string) func(*storage.Message) time.Time {
	switch field {
	case "item:DateTimeReceived":
		return func(m *storage.Message) time.Time { return m.InternalDate.Truncate(time.Second) }
	case "item:DateTimeCreated":
		return func(m *storage.Message) time.Time { return m.CreatedAt.Truncate(time.Second) }
	case "item:DateTimeSent":
		return func(m *storage.Message) time.Time {
			sent := indexedMsgHeaders(h.ms, m).SentDate
			if sent.IsZero() {
				sent = m.InternalDate
			}
			return sent.Truncate(time.Second)
		}
	default:
		return nil
	}
}

func (h *ewsHandler) filterMailPage(ctx context.Context, items []*storage.Message, restriction *protocolNode) ([]*storage.Message, bool) {
	if restriction == nil {
		return items, true
	}
	if len(restriction.Children) != 1 {
		return nil, false
	}
	query := restriction.Children[0]
	field := nodeAttr(query.child("FieldURI"), "FieldURI")
	date := h.mailQueryDate(field)
	if t := traceRequestFromContext(ctx); t != nil {
		switch field {
		case "item:DateTimeCreated", "item:DateTimeReceived", "item:DateTimeSent", "item:LastModifiedTime":
			t.EWSItemDateFilter = field
		}
	}
	value := parseASTime(nodeAttr(query.child("FieldURIOrConstant").child("Constant"), "Value"))
	if date == nil || value == nil || len(query.Children) != 2 {
		return nil, false
	}
	var match func(int) bool
	switch query.Name.Local {
	case "IsLessThanOrEqualTo":
		match = func(cmp int) bool { return cmp <= 0 }
	case "IsLessThan":
		match = func(cmp int) bool { return cmp < 0 }
	case "IsGreaterThanOrEqualTo":
		match = func(cmp int) bool { return cmp >= 0 }
	case "IsGreaterThan":
		match = func(cmp int) bool { return cmp > 0 }
	case "IsEqualTo":
		match = func(cmp int) bool { return cmp == 0 }
	case "IsNotEqualTo":
		match = func(cmp int) bool { return cmp != 0 }
	default:
		return nil, false
	}
	return slices.DeleteFunc(items, func(m *storage.Message) bool { return !match(date(m).Compare(*value)) }), true
}
