// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"fmt"
	"strconv"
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
