package flowsync

import (
	"context"

	"github.com/tayga/tms/internal/storage"
)

func (h *ewsHandler) mailboxMessageCounts(ctx context.Context, mailboxes []*storage.Mailbox) (map[string]storage.MailboxMessageCounts, error) {
	if reader, ok := h.store.(storage.MailboxCountsReader); ok {
		ids := make([]string, 0, len(mailboxes))
		for _, box := range mailboxes {
			ids = append(ids, box.ID)
		}
		return reader.CountMailboxMessages(ctx, ids)
	}
	counts := make(map[string]storage.MailboxMessageCounts, len(mailboxes))
	for _, box := range mailboxes {
		messages, err := h.store.ListMessages(ctx, box.ID)
		if err != nil {
			return nil, err
		}
		value := storage.MailboxMessageCounts{Total: len(messages)}
		for _, message := range messages {
			if !storage.HasFlag(message.Flags, `\Seen`) {
				value.Unread++
			}
		}
		counts[box.ID] = value
	}
	return counts, nil
}
