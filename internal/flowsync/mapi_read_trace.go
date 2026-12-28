// SPDX-License-Identifier: Apache-2.0
package flowsync

import (
	"context"
	"fmt"
)

const (
	mapiMaxLoggedReads = 16
	mapiMaxLoggedTags  = 128
)

// Only protocol metadata belongs here. Property values, entry IDs, folder
// names, streams, and request bodies are intentionally absent.
type mapiPropertyRead struct {
	Operation    string   `json:"operation"`
	Object       string   `json:"object"`
	HandleIndex  *int     `json:"handle_index,omitempty"`
	SizeLimit    *int     `json:"size_limit,omitempty"`
	WantUnicode  *uint16  `json:"want_unicode,omitempty"`
	CodePage     uint32   `json:"code_page,omitempty"`
	Status       string   `json:"status"`
	TagCount     int      `json:"tag_count"`
	RowLayout    *byte    `json:"row_layout,omitempty"`
	ResponseSize int      `json:"response_bytes"`
	Tags         []string `json:"tags"`
	Truncated    bool     `json:"truncated,omitempty"`
}

func startMAPIPropertyRead(ctx context.Context, operation, object string, tags []uint32) *mapiPropertyRead {
	trace := traceRequestFromContext(ctx)
	if trace == nil {
		return nil
	}
	if len(trace.MAPIPropertyReads) >= mapiMaxLoggedReads {
		trace.MAPIPropertyReadsTruncated = true
		return nil
	}
	count := min(len(tags), mapiMaxLoggedTags-trace.mapiReadTags)
	read := &mapiPropertyRead{Operation: operation, Object: object, TagCount: len(tags), Tags: make([]string, count), Truncated: count < len(tags)}
	for i, tag := range tags[:count] {
		read.Tags[i] = fmt.Sprintf("0x%08x", tag)
	}
	trace.mapiReadTags += count
	trace.MAPIPropertyReads = append(trace.MAPIPropertyReads, read)
	return read
}

func (r *mapiPropertyRead) property(index int, status uint32, size int) {
	if r != nil && index < len(r.Tags) {
		r.Tags[index] += fmt.Sprintf(":0x%08x:%d", status, size)
	}
}

func (r *mapiPropertyRead) finish(status uint32, size int) {
	if r != nil {
		r.Status = fmt.Sprintf("0x%08x", status)
		r.ResponseSize = size
	}
}

func (b *mapiROPBatch) propertyObjectRole(object mapiObject) string {
	switch object.kind {
	case mapiLogonObject:
		return "mailbox"
	case mapiFolderObject:
		if b.tree == nil || b.tree.folders[object.folder].fid == 0 {
			return "unknown_folder"
		}
		switch object.folder {
		case b.tree.special[0]:
			return "mailbox_root"
		case b.tree.special[3]:
			return "message_root"
		case b.tree.special[4]:
			return "inbox"
		case b.tree.special[5]:
			return "outbox"
		case b.tree.special[6]:
			return "sent_items"
		case b.tree.special[7]:
			return "deleted_items"
		case b.tree.defaults[kindCalendar]:
			return "default_calendar"
		case b.tree.defaults[kindContacts]:
			return "default_contacts"
		case b.tree.defaults[kindNotes]:
			return "default_notes"
		case b.tree.defaults[kindTasks]:
			return "default_tasks"
		case b.tree.drafts:
			return "drafts_folder"
		}
		switch b.tree.folders[object.folder].kind {
		case kindCalendar:
			return "calendar"
		case kindContacts:
			return "contacts"
		case kindNotes:
			return "notes"
		default:
			return "folder"
		}
	case mapiMessageObject:
		return "message"
	case mapiAttachmentObject, mapiOutAttachmentObject:
		return "attachment"
	case mapiDraftObject:
		return "draft"
	case mapiAssociatedObject:
		if object.associated != nil && object.associated.normal {
			return "private_metadata"
		}
		return "associated_message"
	case mapiPIMObject:
		return "calendar_contact_or_note_item"
	default:
		return "unknown"
	}
}
