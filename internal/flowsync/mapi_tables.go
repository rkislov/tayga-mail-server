// SPDX-License-Identifier: Apache-2.0
// Copyright 2024-2026 Кислов Роман Сергеевич.

package flowsync

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"

	"github.com/tayga/tms/internal/storage"
)

func (tree *mapiFolderTree) children(parent uint64, depth bool) []mapiFolder {
	var rows []mapiFolder
	for _, id := range tree.order {
		folder := tree.folders[id]
		ancestor := folder.parent
		for steps := 0; ancestor != 0 && steps < len(tree.folders); steps++ {
			if ancestor == parent {
				rows = append(rows, folder)
				break
			}
			if !depth {
				break
			}
			ancestor = tree.folders[ancestor].parent
		}
	}
	return rows
}

func (b *mapiROPBatch) openTable(ctx context.Context, r *mapiReader, op byte, folder mapiObject) []byte {
	output, flags := int(r.number(1)), r.number(1)
	if folder.kind != mapiFolderObject {
		return mapiROPResult(op, output, mapiInvalidObject)
	}
	if !b.folderAllowed(ctx, b.tree.folders[folder.folder]) {
		return mapiROPResult(op, output, mapiAccessDenied)
	}
	table := mapiObject{logon: folder.logon, folder: folder.folder}
	var count int
	if op == ropGetHierarchyTable {
		table.kind = mapiHierarchyObject
		table.depth = flags&0x04 != 0
		table.empty = flags&0x20 != 0 // This store has no recoverable, soft-deleted folders.
		if !table.empty {
			count = len(b.visibleChildren(ctx, table.folder, table.depth))
		}
	} else {
		table.kind = mapiContentsObject
		table.faiTable = flags&2 != 0
		table.empty = flags&0x20 != 0 || table.faiTable && b.tree.folders[folder.folder].shared
		if table.faiTable && !table.empty {
			var ok bool
			count, _, ok = b.associatedStatus(ctx, table.folder)
			if !ok {
				return mapiROPResult(op, output, mapiCallFailed)
			}
		} else if !table.empty {
			var ok bool
			count, ok = b.messageCount(ctx, table.folder)
			if !ok {
				return mapiROPResult(op, output, mapiCallFailed)
			}
		}
	}
	if status := b.addHandle(output, table); status != 0 {
		return mapiROPResult(op, output, status)
	}
	return binary.LittleEndian.AppendUint32(mapiROPResult(op, output, 0), uint32(min(count, math.MaxUint32)))
}

func (b *mapiROPBatch) messageCount(ctx context.Context, folder uint64) (int, bool) {
	f := b.tree.folders[folder]
	if !b.folderAllowed(ctx, f) {
		return 0, false
	}
	if f.folderType == mapiSearchFolder {
		rows, ok := b.searchContents(ctx, folder)
		return len(rows), ok
	}
	if f.kind != kindMail {
		ids, ok := b.pimIDsForFolder(ctx, f)
		return len(ids), ok
	}
	if b.tree.privateContents(folder) {
		count, _, ok := b.propertyItemStatus(ctx, folder, privateContentsScope(folder))
		return count, ok
	}
	id := f.mailbox
	if id == "" {
		return 0, true
	}
	pager, ok := b.store.(storage.MAPIMessageReader)
	if !ok {
		return 0, false
	}
	counts, err := pager.CountMAPIMessages(ctx, id)
	return counts.Total, err == nil
}

// MS-OXCTABL 3.2.5.6-7. The table operations run synchronously, so
// GetStatus reports completion and there is no asynchronous work to abort.
func (b *mapiROPBatch) tableStatus(ctx context.Context, op byte, index int, object mapiObject) []byte {
	if object.kind == 0 {
		return mapiROPResult(op, index, mapiInvalidObject)
	}
	if !object.kind.isTable() || op == ropAbort && object.kind != mapiContentsObject && object.kind != mapiHierarchyObject {
		return mapiROPResult(op, index, mapiNotSupported)
	}
	if !b.folderAllowed(ctx, b.tree.folders[object.folder]) {
		return mapiROPResult(op, index, mapiAccessDenied)
	}
	if op == ropAbort {
		const unableToAbort = 0x80040114
		return mapiROPResult(op, index, unableToAbort)
	}
	return append(mapiROPResult(op, index, 0), 0)
}

func (b *mapiROPBatch) tablePosition(ctx context.Context, r *mapiReader, op byte, handle uint32, index int, object mapiObject) []byte {
	var numerator, denominator uint64
	if op == ropSeekRowFractional {
		numerator, denominator = r.number(4), r.number(4)
		if denominator == 0 {
			return mapiROPResult(op, index, mapiInvalidParameter)
		}
		if object.kind != 0 && !object.kind.isTable() {
			return mapiROPResult(op, index, mapiNotSupported)
		}
	}
	var origin, countResult uint64
	var count int64
	if op == ropSeekRow {
		origin = r.number(1)
		count = int64(int32(r.number(4)))
		countResult = r.number(1)
		if origin > 2 || countResult > 1 {
			return mapiROPResult(op, index, mapiBadROP)
		}
	}
	total := 0
	if object.kind.isTable() && !b.folderAllowed(ctx, b.tree.folders[object.folder]) {
		return mapiROPResult(op, index, mapiAccessDenied)
	}
	switch {
	case object.restriction != nil || object.categories != nil:
		var ok bool
		_, total, _, ok = b.sortedTablePage(ctx, object, 0, true)
		if !ok {
			return mapiROPResult(op, index, mapiCallFailed)
		}

	case object.kind == mapiHierarchyObject:
		if !object.empty {
			total = len(b.visibleChildren(ctx, object.folder, object.depth))
		}
	case object.kind == mapiContentsObject:
		if !object.empty {
			var ok bool
			if object.faiTable {
				total, _, ok = b.associatedStatus(ctx, object.folder)
			} else {
				total, ok = b.messageCount(ctx, object.folder)
			}
			if !ok {
				return mapiROPResult(op, index, mapiCallFailed)
			}
		}
	case object.kind == mapiAttachmentTableObject:
		if object.attachmentParent != 0 {
			parent := b.handles[object.attachmentParent]
			if parent.draft == nil {
				return mapiROPResult(op, index, mapiInvalidObject)
			}
			total = len(parent.draft.attachments)
			break
		}
		content := b.currentContent(ctx, object)
		if content == nil {
			return mapiROPResult(op, index, mapiNotFound)
		}
		total = len(content.Attachments)
	case object.kind == mapiPermissionsTableObject:
		rows, ok := b.permissionRows(ctx, object)
		if !ok {
			return mapiROPResult(op, index, mapiCallFailed)
		}
		total = len(rows)
	case object.kind == mapiRulesTableObject:
		rules, err := b.inboxRuleRows(ctx)
		if err != nil {
			return mapiROPResult(op, index, mapiCallFailed)
		}
		total = len(rules)
	default:
		return mapiROPResult(op, index, mapiInvalidObject)
	}
	position := min(object.position, total)
	out := mapiROPResult(op, index, 0)
	if op == ropQueryPosition {
		out = binary.LittleEndian.AppendUint32(out, uint32(min(position, math.MaxUint32)))
		return binary.LittleEndian.AppendUint32(out, uint32(min(total, math.MaxUint32)))
	}
	if op == ropSeekRowFractional {
		// MS-OXCTABL 3.2.5.11. Round to the nearest cursor boundary.
		n := uint64(min(total, math.MaxUint32))
		object.position = int((n*min(numerator, denominator) + denominator/2) / denominator)
		b.handles[handle] = object
		return out
	}
	switch origin {
	case 0:
		position = 0
	case 2:
		position = total
	}
	actual := max(-int64(position), min(count, int64(total-position)))
	object.position = position + int(actual)
	b.handles[handle] = object
	var partial byte
	if actual != count {
		partial = 1
	}
	if countResult == 0 {
		actual = 0
	}
	return binary.LittleEndian.AppendUint32(append(out, partial), uint32(int32(actual)))
}

func (b *mapiROPBatch) queryRows(ctx context.Context, r *mapiReader, handle uint32, index int, object mapiObject, budget int) ([]byte, uint32) {
	flags, forward, requested := r.number(1), r.number(1), int(r.number(2))
	if !object.kind.isTable() {
		return mapiROPResult(ropQueryRows, index, mapiInvalidObject), 0
	}
	if !b.folderAllowed(ctx, b.tree.folders[object.folder]) {
		return mapiROPResult(ropQueryRows, index, mapiAccessDenied), 0
	}
	if object.columns == nil || forward > 1 {
		return mapiROPResult(ropQueryRows, index, mapiBadROP), 0
	}
	out := append(mapiROPResult(ropQueryRows, index, 0), 0, 0, 0)
	total, position := 0, object.position
	numRows := 0
	count := min(requested, mapiMaxRows)
	var rows []mapiObject
	if !object.empty {
		var ok bool
		rows, total, position, ok = b.tablePage(ctx, object, count, forward != 0)
		if !ok {
			return mapiROPResult(ropQueryRows, index, mapiCallFailed), 0
		}
	}
	for _, row := range rows {
		data := b.propertyRow(ctx, row, object.columns, 0, nil, nil)
		if len(data) > budget-len(out) {
			if numRows == 0 {
				return nil, mapiBufferSmall
			}
			break
		}
		out = append(out, data...)
		numRows++
		if row.kind == mapiMessageObject {
			b.rememberMessage(row.folder, row.message)
		} else if row.kind == mapiPIMObject {
			b.rememberObject(row.folder, row.pimID)
		}
	}
	// The no-advance flag makes this operation a peek.
	if flags&1 == 0 {
		if forward != 0 {
			position += numRows
		} else {
			position -= numRows
		}
		object.position = position
		b.handles[handle] = object
	}
	switch {
	case position == 0 && forward == 0:
		out[6] = 0 // BOOKMARK_BEGINNING
	case position >= total && forward != 0:
		out[6] = 2 // BOOKMARK_END
	default:
		out[6] = 1 // BOOKMARK_CURRENT
	}
	binary.LittleEndian.PutUint16(out[7:], uint16(numRows))
	return out, 0
}

func (b *mapiROPBatch) tablePage(ctx context.Context, object mapiObject, count int, forward bool) ([]mapiObject, int, int, bool) {
	var rows []mapiObject
	folder := b.tree.folders[object.folder]
	dateOrder := b.dateOrder(object)
	if object.restriction != nil || len(object.sort) != 0 && !dateOrder {
		return b.sortedTablePage(ctx, object, count, forward)
	}
	if folder.folderType == mapiSearchFolder && object.kind == mapiContentsObject && !object.faiTable {
		items, ok := b.searchContents(ctx, folder.fid)
		if !ok {
			return nil, 0, 0, false
		}
		return mapiTableRowsPage(items, object.position, count, forward)
	}
	if object.faiTable || object.kind == mapiContentsObject && b.tree.privateContents(object.folder) {
		if object.empty {
			return nil, 0, 0, true
		}
		items, ok := b.associatedRows(ctx, object)
		if !ok {
			return nil, 0, 0, false
		}
		return mapiTableRowsPage(items, object.position, count, forward)
	}
	if object.kind == mapiPermissionsTableObject {
		items, ok := b.permissionRows(ctx, object)
		if !ok {
			return nil, 0, 0, false
		}
		return mapiTableRowsPage(items, object.position, count, forward)
	}
	if object.kind == mapiRulesTableObject {
		rules, err := b.inboxRuleRows(ctx)
		if err != nil {
			return nil, 0, 0, false
		}
		position := min(object.position, len(rules))
		low, high := mapiPageBounds(position, count, forward, len(rules))
		for _, rule := range rules[low:high] {
			rows = append(rows, mapiObject{kind: mapiRuleObject, folder: object.folder, rule: rule})
		}
		if !forward {
			slices.Reverse(rows)
		}
		return rows, len(rules), position, true
	}
	if object.kind == mapiAttachmentTableObject {
		if object.attachmentParent != 0 {
			parent := b.handles[object.attachmentParent]
			if parent.draft == nil {
				return nil, 0, 0, false
			}
			ids := slices.Sorted(maps.Keys(parent.draft.attachments))
			position := min(object.position, len(ids))
			low, high := mapiPageBounds(position, count, forward, len(ids))
			for _, id := range ids[low:high] {
				rows = append(rows, mapiObject{kind: mapiOutAttachmentObject, folder: object.folder, part: id,
					outAttachment: &mapiOutAttachment{file: parent.draft.attachments[id]}})
			}
			if !forward {
				slices.Reverse(rows)
			}
			return rows, len(ids), position, true
		}
		content := b.currentContent(ctx, object)
		if content == nil {
			return nil, 0, 0, false
		}
		total := len(content.Attachments)
		position := min(object.position, total)
		low, high := mapiPageBounds(position, count, forward, total)
		row := object
		row.kind = mapiAttachmentObject
		for part := low; part < high; part++ {
			row.part = part
			rows = append(rows, row)
		}
		if !forward {
			slices.Reverse(rows)
		}
		return rows, total, position, true
	}
	if object.kind == mapiHierarchyObject {
		folders := b.visibleChildren(ctx, object.folder, object.depth)
		total := len(folders)
		position := min(object.position, total)
		low, high := mapiPageBounds(position, count, forward, total)
		for _, folder := range folders[low:high] {
			rows = append(rows, mapiObject{kind: mapiFolderObject, folder: folder.fid})
		}
		if !forward {
			slices.Reverse(rows)
		}
		return rows, total, position, true
	}
	if folder.kind != kindMail {
		ids, ok := b.pimIDsForFolder(ctx, folder)
		if !ok {
			return nil, 0, 0, false
		}
		total := len(ids)
		position := min(object.position, total)
		low, high := mapiPageBounds(position, count, forward, total)
		for _, id := range ids[low:high] {
			row := b.loadPIM(ctx, folder, id)
			if row == nil {
				// The collection changed after the table snapshot.
				return nil, 0, 0, false
			}
			rows = append(rows, mapiObject{kind: mapiPIMObject, folder: folder.fid, pim: row, pimID: id})
		}
		if !forward {
			slices.Reverse(rows)
		}
		return rows, total, position, true
	}
	if folder.mailbox == "" {
		return nil, 0, 0, true
	}
	pager, ok := b.store.(storage.MAPIMessageReader)
	if !ok {
		return nil, 0, 0, false
	}
	start := object.position
	if !forward {
		start = max(start-count, 0)
	}
	ascending := dateOrder && !object.sort[0].descending
	page, err := pager.ListMAPIMessagePage(ctx, folder.mailbox, max(count, 1), start, ascending)
	if err != nil {
		return nil, 0, 0, false
	}
	position := min(object.position, page.Total)
	low, high := mapiPageBounds(position, count, forward, page.Total)
	if !forward && page.Offset != low {
		page, err = pager.ListMAPIMessagePage(ctx, folder.mailbox, max(count, 1), low, ascending)
		if err != nil {
			return nil, 0, 0, false
		}
		position = min(object.position, page.Total)
		low, high = mapiPageBounds(position, count, false, page.Total)
		if page.Offset != low {
			return nil, 0, 0, false
		}
	}
	count = high - low
	for _, msg := range page.Messages[:min(count, len(page.Messages))] {
		if msg.MailboxID != folder.mailbox {
			return nil, 0, 0, false
		}
		rows = append(rows, mapiObject{kind: mapiMessageObject, folder: folder.fid, message: msg})
	}
	if !forward {
		slices.Reverse(rows)
	}
	return rows, page.Total, position, true
}

func mapiPageBounds(position, count int, forward bool, total int) (start, end int) {
	if forward {
		return position, min(position+count, total)
	}
	return max(position-count, 0), position
}

func (b *mapiROPBatch) rememberMessage(folder uint64, msg *storage.Message) {
	b.rememberObject(folder, msg.ID)
}

func (b *mapiROPBatch) rememberObject(folder uint64, rawID string) {
	if b.messages == nil {
		b.messages = make(map[uint64]mapiMessageRef)
	}
	id := b.messageID(rawID)
	if len(b.messages) >= mapiMaxMessageRefs {
		// Reserve space for the current result without retaining whole mailboxes.
		for stale := range b.messages {
			if stale != id {
				delete(b.messages, stale)
				break
			}
		}
	}
	b.messages[id] = mapiMessageRef{folder, rawID}
}

func (b *mapiROPBatch) openMessage(ctx context.Context, r *mapiReader, object mapiObject, budget int) (response []byte) {
	output := int(r.number(1))
	codePage := uint16(r.number(2))
	folder, flags, mid := r.number(8), r.number(1), r.number(8)
	stage := "request"
	if trace := traceRequestFromContext(ctx); trace != nil {
		defer func() {
			if r.bad || len(response) < 6 || len(trace.MAPIMessageOpenErrors) >= mapiMaxLoggedReads {
				return
			}
			if code := binary.LittleEndian.Uint32(response[2:6]); code != 0 {
				role := b.propertyObjectRole(mapiObject{kind: mapiFolderObject, folder: folder})
				trace.MAPIMessageOpenErrors = append(trace.MAPIMessageOpenErrors,
					fmt.Sprintf("%s:%s:flags=0x%02x:0x%08x", role, stage, flags, code))
			}
		}()
	}
	if object.kind != mapiLogonObject && object.kind != mapiFolderObject {
		return mapiROPResult(ropOpenMessage, output, mapiInvalidObject)
	}
	if flags&3 != 0 && flags&3 != 1 && flags&3 != 3 {
		return mapiROPResult(ropOpenMessage, output, mapiAccessDenied)
	}
	if flags&4 != 0 {
		return mapiROPResult(ropOpenMessage, output, mapiNotFound)
	}
	stage = "folder"
	ref, found := b.messages[mid]
	box, inside := b.tree.folders[folder]
	if !inside || !b.folderAllowed(ctx, box) || object.kind == mapiFolderObject && object.folder != folder {
		return mapiROPResult(ropOpenMessage, output, mapiNotFound)
	}
	if !found || ref.folder != folder || b.messageID(ref.id) != mid {
		stage = "lookup"
		reader, ok := b.store.(interface {
			MAPISyncObject(context.Context, string, string, uint64) (string, error)
		})
		if !ok || uint16(mid) != 1 {
			return mapiROPResult(ropOpenMessage, output, mapiNotFound)
		}
		id, err := reader.MAPISyncObject(ctx, b.user.ID, mapiSyncScope(mapiSyncContents, folder), mapiGlobalCounter(mid))
		if errors.Is(err, storage.ErrNotFound) {
			stage = "private_lookup"
			return b.openAssociated(ctx, output, object.logon, box, mapiGlobalCounter(mid), flags)
		}
		if err != nil {
			return mapiROPResult(ropOpenMessage, output, mapiCallFailed)
		}
		if b.messageID(id) != mid {
			return mapiROPResult(ropOpenMessage, output, mapiNotFound)
		}
		ref = mapiMessageRef{folder, id}
	}
	if box.kind != kindMail {
		stage = "pim"
		record := b.loadPIM(ctx, box, ref.id)
		if record == nil {
			return mapiROPResult(ropOpenMessage, output, mapiNotFound)
		}
		object := mapiObject{kind: mapiPIMObject, logon: object.logon, folder: folder, pimID: ref.id}
		if flags&1 != 0 && b.pimWritable(ctx, box) {
			object.pimEdit = &mapiPIMEdit{version: record.version}
		} else if flags&3 == 1 {
			return mapiROPResult(ropOpenMessage, output, mapiAccessDenied)
		}
		status := b.addHandle(output, object)
		out := mapiROPResult(ropOpenMessage, output, status)
		if status == 0 {
			out = mapiUnicode(append(out, 1, 1, 4), mapiLimitText(record.title))
			out = append(out, 0, 0, 0, 0, 0)
		}
		return out
	}
	stage = "mail"
	msg, err := b.store.GetMessageByID(ctx, ref.id)
	if err != nil || msg.MailboxID != box.mailbox || storage.HasFlag(msg.Flags, "\\Deleted") {
		return mapiROPResult(ropOpenMessage, output, mapiNotFound)
	}
	opened := mapiObject{kind: mapiMessageObject, logon: object.logon, folder: folder, message: msg}
	status := uint32(0)
	if flags&1 != 0 && b.draftFolder(folder) {
		if draft, ok := b.loadDraft(msg, codePage); ok {
			opened.kind, opened.draft = mapiDraftObject, draft
			status = b.addDraftHandle(output, opened)
		}
	}
	if opened.kind == mapiMessageObject {
		if flags&3 == 1 {
			return mapiROPResult(ropOpenMessage, output, mapiAccessDenied)
		}
		status = b.addHandle(output, opened)
	}
	if status != 0 {
		return mapiROPResult(ropOpenMessage, output, status)
	}
	out := append(mapiROPResult(ropOpenMessage, output, 0), 0, 1, 4)
	out = mapiUnicode(out, mapiLimitText(msg.Subject))
	if opened.kind == mapiDraftObject {
		out = binary.LittleEndian.AppendUint16(out, uint16(len(opened.draft.recipients)))
		out = append(out, 0, 0) // The standard SMTP address fields do not need extra columns.
		out, _ = appendDraftRecipientRows(out, opened.draft, 0, budget, false)
		return out
	}
	return append(out, 0, 0, 0, 0, 0) // Recipient count, column count, and row count.
}

func mapiLimitText(value string) string {
	const limit = 1024
	if len(value) <= limit {
		return value
	}
	for i := range value {
		if i >= limit {
			return value[:i]
		}
	}
	return value
}

const mapiFolderClass = "IPF.Note"

func (b *mapiROPBatch) getProperties(ctx context.Context, index int, object mapiObject, tags []uint32, size int, wantUnicode uint16) []byte {
	read := startMAPIPropertyRead(ctx, "RopGetPropertiesSpecific", b.propertyObjectRole(object), tags)
	if read != nil {
		read.HandleIndex, read.SizeLimit, read.WantUnicode = &index, &size, &wantUnicode
	}
	respond := func(status uint32, row []byte) []byte {
		response := append(mapiROPResult(ropGetProperties, index, status), row...)
		read.finish(status, len(response))
		return response
	}
	if object.kind != mapiLogonObject && object.kind != mapiFolderObject && object.kind != mapiMessageObject &&
		object.kind != mapiAttachmentObject && object.kind != mapiDraftObject && object.kind != mapiPIMObject &&
		object.kind != mapiOutAttachmentObject && object.kind != mapiAssociatedObject {
		return respond(mapiInvalidObject, nil)
	}
	if object.kind != mapiLogonObject && !b.folderAllowed(ctx, b.tree.folders[object.folder]) {
		return respond(mapiAccessDenied, nil)
	}
	if object.kind == mapiPIMObject {
		object.pim = b.loadPIM(ctx, b.tree.folders[object.folder], object.pimID)
		if object.pim == nil && object.pimEdit != nil && object.pimEdit.version == "" {
			object.pim = &mapiPIMRecord{id: object.pimID}
		}
		if object.pim == nil {
			return respond(mapiNotFound, nil)
		}
	}
	var content *messageContent
	if object.kind == mapiMessageObject || object.kind == mapiAttachmentObject {
		message, err := b.store.GetMessageByID(ctx, object.message.ID)
		if err != nil || message.MailboxID != b.tree.folders[object.folder].mailbox || storage.HasFlag(message.Flags, "\\Deleted") {
			return respond(mapiNotFound, nil)
		}
		object.message = message
		for _, tag := range tags {
			if uint16(tag) == 0 {
				for _, col := range mapiRowColumns(object.kind, kindMail) {
					if col>>16 == tag>>16 {
						tag = col
						break
					}
				}
			}
			if object.kind == mapiMessageObject && (tag == 0x1000001f || tag == 0x10130102 || tag == 0x0e1b000b) ||
				object.kind == mapiAttachmentObject && tag == 0x37010102 {
				content = b.currentContent(ctx, object)
				break
			}
		}
	}
	if saved := b.pendingSaves[object.imported]; saved != nil {
		var receipts map[uint64]uint64
		if object.kind == mapiDraftObject && object.draft.importOnly && object.imported.collector != 0 &&
			len(tags) == 1 && tags[0] == fxChangeKey {
			receipts = b.trashImportsFor(object)
		}
		// Reserve the exact row size before any writes. The server allocates
		// the fixed-width change key only when the preceding save commits.
		answer := append(mapiROPResult(ropGetProperties, index, 0), b.typedPropertyRow(ctx, object, tags, size, nil, nil, wantUnicode != 0)...)
		b.effects = append(b.effects, mapiWriteEffect{answer: answer, apply: func(ctx context.Context) uint32 {
			if saved.status != 0 {
				read.finish(saved.status, 6)
				return saved.status
			}
			row := b.typedPropertyRow(ctx, object, tags, size, nil, read, wantUnicode != 0)
			if saved.counter == 0 || len(row) != len(answer)-6 {
				read.finish(mapiCallFailed, 6)
				return mapiCallFailed
			}
			copy(answer[6:], row)
			if receipts != nil && saved.key != 0 && len(row) == 25 && row[0] == 0 && binary.LittleEndian.Uint16(row[1:]) == 22 {
				if len(receipts) >= 256 {
					clear(receipts)
				}
				receipts[saved.key] = saved.counter
			}
			read.finish(0, len(answer))
			return 0
		}})
		return answer
	}
	return respond(0, b.typedPropertyRow(ctx, object, tags, size, content, read, wantUnicode != 0))
}

func (b *mapiROPBatch) readBody(message *storage.Message) *messageContent {
	return b.readMAPIBody(message, 2<<20)
}

func (b *mapiROPBatch) readMAPIBody(message *storage.Message, maxMessage int64) *messageContent {
	if b.mail == nil || message.FilePath == "" || message.Size > maxMessage {
		return nil
	}
	file, err := b.mail.Open(message.FilePath)
	if err != nil {
		return nil
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxMessage+1))
	if err != nil || int64(len(raw)) > maxMessage {
		return nil
	}
	content, err := parseMessageContent(raw)
	if err != nil {
		return nil
	}
	return &content
}

type mapiProperty struct {
	actual uint16
	wire   []byte
	err    uint32
}

func (b *mapiROPBatch) propertyRow(ctx context.Context, object mapiObject, tags []uint32, valueLimit int, content *messageContent, read *mapiPropertyRead) []byte {
	return b.typedPropertyRow(ctx, object, tags, valueLimit, content, read, true)
}

func (b *mapiROPBatch) typedPropertyRow(ctx context.Context, object mapiObject, tags []uint32, valueLimit int, content *messageContent, read *mapiPropertyRead, unicode bool) []byte {
	var candidates []uint32
	values := make([]mapiProperty, len(tags))
	flags := byte(0)
	for i, tag := range tags {
		if uint16(tag) == 0 {
			if candidates == nil {
				candidates = propertyCandidates(object)
				if candidates == nil {
					candidates = mapiRowColumns(object.kind, b.tree.folders[object.folder].kind)
				}
			}
			// MS-OXCDATA 2.11.6 places the type before the optional row flag.
			for _, candidate := range candidates {
				if candidate>>16 == tag>>16 {
					tag = candidate
					break
				}
			}
			values[i].actual = uint16(tag)
		}
		var value []byte
		if uint16(tag) != 0 {
			value = b.property(ctx, object, tag)
		}
		if values[i].actual != 0 && value != nil {
			var send byte
			if unicode {
				send = 8
			}
			wireTag, converted, ok := mapiCopyStrings(tag, value, send)
			if ok {
				values[i].actual = uint16(wireTag)
				value = converted
			} else {
				value = nil
			}
		}
		tooLarge := false
		const maxInlineProperty = 12 << 10
		if object.kind == mapiAttachmentObject && tag == 0x37010102 {
			if part := mapiAttachmentAt(content, object.part); part != nil {
				tooLarge = len(part.Data) > maxInlineProperty
			}
		}
		if object.kind == mapiMessageObject && content != nil {
			switch tag {
			case 0x1000001f: // PidTagBody
				if len(content.Text) <= maxInlineProperty {
					value = mapiUnicode(nil, content.Text)
				} else {
					tooLarge = true
				}
			case 0x10130102: // PidTagHtml
				if content.HTML != "" && len(content.HTML) <= maxInlineProperty {
					value = mapiBinaryProperty([]byte(content.HTML))
				}
				tooLarge = len(content.HTML) > maxInlineProperty
			case 0x0e1b000b: // PidTagHasAttachments
				value = []byte{0}
				if len(content.Attachments) != 0 {
					value[0] = 1
				}
			}
		}
		switch {
		case tooLarge || valueLimit != 0 && len(value) > valueLimit:
			values[i].err = mapiOutOfMemory // The client can retrieve the value in a stream.
			flags = 1
		case value == nil:
			values[i].err = mapiNotFound
			flags = 1
		default:
			values[i].wire = value
		}
		if uint16(tags[i]) == 0 && values[i].err != 0 {
			values[i].actual = 0x000a
		}
		read.property(i, values[i].err, len(values[i].wire))
	}
	if read != nil {
		read.RowLayout = &flags
	}
	out := []byte{flags}
	for _, value := range values {
		if value.actual != 0 {
			out = binary.LittleEndian.AppendUint16(out, value.actual)
		}
		if flags != 0 {
			if value.err != 0 {
				out = binary.LittleEndian.AppendUint32(append(out, 0x0a), value.err)
				continue
			}
			out = append(out, 0)
		}
		out = append(out, value.wire...)
	}
	return out
}

func (b *mapiROPBatch) property(ctx context.Context, object mapiObject, tag uint32) []byte {
	if tag == 0x0e170003 && object.kind == mapiMessageObject && object.message != nil {
		var v map[uint64]uint32
		if _, code := b.localState(ctx, object.folder, localStatus, &v); code == 0 {
			return mapiWords(v[b.messageID(object.message.ID)])
		}
		return nil
	}
	if object.kind == mapiCategoryObject {
		return b.tableRowProperty(object, tag)
	}
	if object.kind == mapiPermissionObject {
		return object.permission.property(tag)
	}
	if object.kind == mapiMessageObject || object.kind == mapiPIMObject || object.kind == mapiAssociatedObject && object.associated.key != 0 {
		if value := b.tableRowProperty(object, tag); value != nil {
			return value
		}
	}
	folder := b.tree.folders[object.folder]
	kind := uint16(tag)
	switch tag >> 16 {
	case 0x0ff4: // PidTagAccess
		if kind == 3 {
			if object.kind == mapiFolderObject {
				var access uint32 = 2 // Read.
				if b.pimWritable(ctx, folder) || b.mail != nil && (b.draftFolder(object.folder) || b.appendFolder(folder)) {
					access |= 0x10 // Create normal contents.
				}
				_, storesViews := b.store.(associatedStore)
				_, allocates := b.store.(mapiReplicaStore)
				if storesViews && allocates && !folder.shared && b.folderAllowed(ctx, folder) {
					access |= 0x20 // Create associated contents.
					if b.tree.privateContents(object.folder) {
						access |= 0x10
					}
				}
				return mapiWords(access)
			}
			if object.pimEdit != nil && b.pimWritable(ctx, folder) {
				return mapiWords(3)
			}
			if object.kind == mapiDraftObject && !object.draft.readOnly && !object.draft.submitted ||
				object.kind == mapiAssociatedObject && !object.associated.readOnly {
				return mapiWords(3) // Read and modify.
			}
			return mapiWords(2) // Read.
		}
	case 0x0ff7: // PidTagAccessLevel
		if kind == 3 {
			if object.pimEdit != nil && b.pimWritable(ctx, folder) {
				return mapiWords(1)
			}
			if object.kind == mapiDraftObject && !object.draft.readOnly && !object.draft.submitted ||
				object.kind == mapiAssociatedObject && !object.associated.readOnly {
				return mapiWords(1)
			}
			return mapiWords(0) // Read-only.
		}
	case 0x3001: // PidTagDisplayName
		switch object.kind {
		case mapiFolderObject:
			return mapiTextProperty(kind, folder.name)
		case mapiLogonObject:
			name := b.user.DisplayName
			if name == "" {
				name = b.user.Email
			}
			return mapiTextProperty(kind, name)
		}
	case 0x0ffe: // PidTagObjectType
		if kind == 3 {
			switch object.kind {
			case mapiLogonObject:
				return mapiWords(1)
			case mapiFolderObject:
				return mapiWords(3)
			case mapiMessageObject, mapiDraftObject, mapiPIMObject, mapiAssociatedObject:
				return mapiWords(5)
			case mapiAttachmentObject, mapiOutAttachmentObject:
				return mapiWords(7)
			}
		}
	}
	switch object.kind {
	case mapiLogonObject:
		owner := nspiEntry{user: b.user}
		switch tag {
		case 0x661b0102: // PidTagMailboxOwnerEntryId
			return mapiBinaryProperty(nspiPermanentID(owner.dn(), owner.displayType()))
		case 0x661c001e, 0x661c001f: // PidTagMailboxOwnerName
			return mapiTextProperty(kind, owner.name())
		case 0x666d0003: // PidTagMaximumSubmitMessageSize, in KiB.
			return mapiWords(maxSubmissionMessageBytes / 1024)
		case 0x67070102: // PR_USER_GUID
			return mapiBinaryProperty(owner.objectGUID())
		case 0x341d001f: // PR_SERVER_TYPE_DISPLAY_NAME
			return mapiTextProperty(kind, "Tayga")
		case 0x0e5c000b: // PR_CI_SEARCH_ENABLED
			return []byte{0}
		case 0x35e20102: // PidTagIpmOutboxEntryId
			return mapiBinaryProperty(b.folderEntryID(b.tree.special[5]))
		case 0x35e40102: // PidTagIpmSentMailEntryId
			return mapiBinaryProperty(b.folderEntryID(b.tree.special[6]))
		}
		if tag == mapiAdditionalRenEntryIDsEx || tag == mapiOSTID {
			return b.readFolderProperty(ctx, b.tree.special[0], tag)
		}
	case mapiFolderObject:
		return b.folderProperty(ctx, folder, tag)
	case mapiMessageObject:
		if tag == fxChangeKey {
			return b.storedChangeKey(ctx, object.folder, object.message)
		}
		return b.messageProperty(object, tag)
	case mapiAttachmentObject:
		return b.attachmentProperty(ctx, object, tag)
	case mapiOutAttachmentObject:
		return mapiFileProperty(&object.outAttachment.file, object.part, tag)
	case mapiDraftObject:
		if object.draft.importOnly {
			if saved := b.pendingSaves[object.imported]; saved != nil {
				// Both are fixed-width. The row is rebuilt by getProperties
				// after the preceding SaveChangesMessage has committed.
				switch tag {
				case fxChangeKey:
					return mapiBinaryProperty(mapiXID(b.syncReplica(), saved.counter))
				case 0x674a0014:
					return binary.LittleEndian.AppendUint64(nil, mapiReplicaID(saved.key))
				}
			}
			if tag == fxChangeKey && object.draft.stored != nil {
				return b.storedChangeKey(ctx, object.folder, object.draft.stored)
			}
		}
		return b.draftProperty(object, tag)
	case mapiAssociatedObject:
		key := object.associated.key
		if saved := b.pendingSaves[object.imported]; saved != nil {
			key = saved.key
			// Reserve the same row width before commit allocates the real MID.
			if key == 0 {
				key = (1 << 48) - 1
			}
		}
		if key == 0 && (tag == fxSourceKey || tag == 0x674a0014 || tag == 0x0fff0102 || tag == 0x0ff60102) {
			return nil
		}
		switch tag {
		case 0x67480014:
			return binary.LittleEndian.AppendUint64(nil, object.folder)
		case 0x0ff60102: // Stable row identity for a private contents table.
			return mapiBinaryProperty(binary.LittleEndian.AppendUint64(nil, mapiReplicaID(key)))
		case 0x0fff0102:
			return mapiBinaryProperty(b.appendEntryReplica(b.storeEntryID(7, object.folder), mapiReplicaID(key)))
		case 0x0e090102:
			return mapiBinaryProperty(b.folderEntryID(object.folder))
		case fxParentSource:
			return mapiBinaryProperty(mapiXID(b.syncReplica(), mapiGlobalCounter(object.folder)))
		case fxAssociated:
			if object.associated.normal {
				return []byte{0}
			}
			return []byte{1}
		case fxSourceKey:
			return mapiBinaryProperty(mapiXID(b.syncReplica(), key))
		case 0x674a0014:
			return binary.LittleEndian.AppendUint64(nil, mapiReplicaID(key))
		case fxChangeKey, fxPredecessor, fxModified:
			if object.imported == nil || object.associated == nil {
				return nil
			}
			counter, modified, foreign := object.imported.before.Counter, object.associated.modified, object.associated.changeKey
			if saved := b.pendingSaves[object.imported]; saved != nil {
				counter, modified, foreign = saved.counter, saved.modified, saved.changeKey
				// The pre-commit sizing pass needs a full-width local XID.
				// getProperties rebuilds the row after the actual save.
				if counter == 0 {
					counter = (1 << 48) - 1
				}
			}
			if counter == 0 {
				return nil
			}
			if tag == fxModified {
				if modified.IsZero() {
					return nil
				}
				return mapiFileTime(modified)
			}
			change := mapiCurrentChange(b.syncReplica(), counter, foreign)
			if tag == fxChangeKey {
				return mapiBinaryProperty(change)
			}
			pcl, ok := mapiReadPCL(object.imported.lineage)
			if !ok || !pcl.include(change) {
				return nil
			}
			return mapiBinaryProperty(pcl.marshal())
		}
		return object.associated.property(tag)
	case mapiPIMObject:
		if object.pimEdit != nil {
			key := tag
			if kind == 0x001e {
				key = tag&0xffff0000 | 0x001f
			}
			if value, ok := object.pimEdit.values[key]; ok {
				switch kind {
				case 0x001e, 0x001f:
					if tag>>16 == 0x1000 && kind == 0x001f && len(value.text) <= 12<<10 {
						return mapiUnicode(nil, value.text)
					}
					return mapiTextProperty(kind, value.text)
				case 0x0102:
					if len(value.raw) <= 12<<10 {
						return mapiBinaryProperty(value.raw)
					}
					return nil
				default:
					return value.raw
				}
			}
		}
		return b.pimProperty(folder, object.pim, tag)
	case mapiRuleObject:
		return b.ruleProperty(object.rule, tag)
	}
	return nil
}

func (b *mapiROPBatch) folderProperty(ctx context.Context, folder mapiFolder, tag uint32) []byte {
	if b.folderPropertyWritable(folder, tag) {
		return b.readFolderProperty(ctx, folder.fid, tag)
	}
	kind := uint16(tag)
	switch tag {
	case fxSourceKey:
		return mapiBinaryProperty(mapiXID(b.syncReplica(), mapiGlobalCounter(folder.fid)))
	case fxParentSource:
		if folder.parent != 0 {
			return mapiBinaryProperty(mapiXID(b.syncReplica(), mapiGlobalCounter(folder.parent)))
		}
	case 0x67480014:
		return binary.LittleEndian.AppendUint64(nil, folder.fid)
	case 0x67490014:
		return binary.LittleEndian.AppendUint64(nil, folder.parent)
	case 0x36010003: // PidTagFolderType
		if folder.parent == 0 {
			return mapiWords(0)
		}
		if folder.folderType != 0 {
			return mapiWords(uint32(folder.folderType))
		}
		return mapiWords(1)
	case mapiContentUnreadCount, mapiLocalCommitTimeMax, mapiDeletedCountTotal:
		return b.folderSyncProperty(ctx, folder, tag)
	case 0x36170003: // PidTagAssociatedContentCount
		if count, _, ok := b.associatedStatus(ctx, folder.fid); ok {
			return mapiWords(uint32(count))
		}
	case 0x36020003: // PidTagContentCount
		if count, ok := b.messageCount(ctx, folder.fid); ok {
			return mapiWords(uint32(min(count, math.MaxUint32)))
		}
	case 0x360a000b: // PidTagSubfolders
		for _, child := range b.tree.folders {
			if child.parent == folder.fid {
				return []byte{1}
			}
		}
		return []byte{0}
	case 0x0fff0102: // PidTagEntryId
		return mapiBinaryProperty(b.folderEntryID(folder.fid))
	case 0x0e090102: // PidTagParentEntryId
		if folder.parent != 0 {
			return mapiBinaryProperty(b.folderEntryID(folder.parent))
		}
	case mapiAppointmentEntryID, mapiContactEntryID, mapiJournalEntryID, mapiNoteEntryID, mapiTaskEntryID, mapiDraftsEntryID:
		if id := b.specialFolderEntryID(folder, tag); id != nil {
			return mapiBinaryProperty(id)
		}
	}
	if tag>>16 == 0x3613 { // PidTagContainerClass
		return mapiTextProperty(kind, b.folderContainerClass(ctx, folder))
	}
	if tag == 0x3004001e { // PidTagComment, String8
		value := b.readFolderProperty(ctx, folder.fid, 0x3004001f)
		if value != nil {
			r := mapiReader{data: value}
			return mapiASCII(nil, mapiDraftString(&r, true, 1252))
		}
	}
	return nil
}

func (b *mapiROPBatch) folderEntryID(fid uint64) []byte {
	return b.storeEntryID(1, fid) // Private Folder.
}

func (b *mapiROPBatch) storeEntryID(kind uint16, fid uint64) []byte {
	id := mapiGUID(make([]byte, 4), mapiStoreGUID(b.user, "mailbox"))
	id = binary.LittleEndian.AppendUint16(id, kind)
	return b.appendEntryReplica(id, fid)
}

func (b *mapiROPBatch) appendEntryReplica(id []byte, objectID uint64) []byte {
	id = mapiGUID(id, mapiStoreGUID(b.user, "replica"))
	wire := binary.LittleEndian.AppendUint64(nil, objectID)
	return append(append(id, wire[2:]...), 0, 0)
}

func (b *mapiROPBatch) storedChangeKey(ctx context.Context, folder uint64, msg *storage.Message) []byte {
	store, ok := b.store.(mapiLineageStore)
	if !ok || msg == nil || b.tree.folders[folder].shared {
		return nil
	}
	scope := mapiSyncScope(mapiSyncContents, folder)
	current, err := store.MAPISyncObserved(ctx, b.user.ID, scope, mapiGlobalCounter(b.messageID(msg.ID)))
	if err != nil || current.ID != msg.ID || current.Counter == 0 || current.Revision != storage.MAPIMessageRevision(msg) {
		return nil
	}
	return mapiBinaryProperty(mapiXID(b.syncReplica(), current.Counter))
}

func (b *mapiROPBatch) messageProperty(object mapiObject, tag uint32) []byte {
	msg := object.message
	kind := uint16(tag)
	switch tag >> 16 {
	case 0x001a:
		if storage.HasFlag(msg.Flags, mapiNDRKeyword) {
			return mapiTextProperty(kind, mapiNDRClass)
		}
		return mapiTextProperty(kind, "IPM.Note")
	case 0x0037, 0x0e1d:
		return mapiTextProperty(kind, msg.Subject)
	case 0x0070:
		return mapiTextProperty(kind, conversationTopic(msg.Subject))
	case 0x0c1a, 0x0c1f, 0x5d01:
		return mapiTextProperty(kind, msg.FromAddr)
	case 0x0e04:
		return mapiTextProperty(kind, msg.ToAddr)
	case 0x1035:
		return mapiTextProperty(kind, msg.MessageID)
	}
	switch tag {
	case fxSourceKey:
		mid := b.messageID(msg.ID)
		return mapiBinaryProperty(mapiXID(b.syncReplica(), mapiGlobalCounter(mid)))
	case fxParentSource:
		return mapiBinaryProperty(mapiXID(b.syncReplica(), mapiGlobalCounter(object.folder)))
	case 0x67480014:
		return binary.LittleEndian.AppendUint64(nil, object.folder)
	case 0x674a0014:
		return binary.LittleEndian.AppendUint64(nil, b.messageID(msg.ID))
	case 0x0e070003:
		if storage.HasFlag(msg.Flags, `\Seen`) {
			return mapiWords(1)
		}
		return mapiWords(0)
	case 0x0e69000b:
		return []byte{byte(bool01(storage.HasFlag(msg.Flags, `\Seen`)))}
	case 0x00710102:
		if b.mail != nil && msg.FilePath != "" {
			if index := validConversationIndex(readMsgHeaders(b.mail, msg.FilePath).ThreadIndex); index != nil {
				return mapiBinaryProperty(index)
			}
		}
	case 0x0e080003:
		return mapiWords(uint32(min(max(msg.Size, 0), math.MaxUint32)))
	case 0x0e060040, 0x00390040:
		return mapiFileTime(msg.InternalDate)
	case 0x30070040: // PidTagCreationTime
		return mapiFileTime(msg.CreatedAt)
	case 0x0e090102:
		return mapiBinaryProperty(b.folderEntryID(object.folder))
	case 0x0fff0102: // PidTagEntryId
		entry := b.storeEntryID(7, object.folder) // Private Message.
		return mapiBinaryProperty(b.appendEntryReplica(entry, b.messageID(msg.ID)))
	}
	return nil
}

func mapiTextProperty(kind uint16, value string) []byte {
	value = mapiLimitText(value)
	switch kind {
	case 0x001e:
		return mapiASCII(nil, value)
	case 0x001f:
		return mapiUnicode(nil, value)
	default:
		return nil
	}
}

func mapiBinaryProperty(value []byte) []byte {
	return append(binary.LittleEndian.AppendUint16(nil, uint16(len(value))), value...)
}

func (b *mapiROPBatch) dateOrder(object mapiObject) bool {
	return !object.faiTable && object.categories == nil && object.kind == mapiContentsObject && b.tree.folders[object.folder].kind == kindMail && len(object.sort) == 1 &&
		(object.sort[0].tag == 0x0e060040 || object.sort[0].tag == 0x00390040)
}
