-- +goose Up
-- Date ordering and bytewise ID ties match the API comparator. The same index
-- supports both ascending and descending scans within a mailbox.
CREATE INDEX messages_mailbox_page ON messages(mailbox_id, internal_date, id COLLATE "C");
-- +goose Down
DROP INDEX messages_mailbox_page;
