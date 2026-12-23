-- +goose Up
CREATE TABLE mapi_mailbox_status (
 mailbox_id TEXT PRIMARY KEY REFERENCES mailboxes(id) ON DELETE CASCADE,
 changed_us INTEGER NOT NULL DEFAULT (cast(unixepoch('subsec')*1000000 AS INTEGER)),
 deleted_total INTEGER NOT NULL DEFAULT 0
);
INSERT INTO mapi_mailbox_status(mailbox_id) SELECT id FROM mailboxes;

-- +goose StatementBegin
CREATE TRIGGER tms_mapi_mailbox_create AFTER INSERT ON mailboxes BEGIN
 INSERT INTO mapi_mailbox_status(mailbox_id) VALUES(NEW.id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER tms_mapi_message_insert AFTER INSERT ON messages BEGIN
 UPDATE mapi_mailbox_status SET changed_us=max(changed_us+1,cast(unixepoch('subsec')*1000000 AS INTEGER))
 WHERE mailbox_id=NEW.mailbox_id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER tms_mapi_message_update AFTER UPDATE ON messages
WHEN (OLD.mailbox_id,OLD.uid,OLD.size,OLD.flags,OLD.internal_date,OLD.file_path,OLD.message_id,
      OLD.subject,OLD.from_addr,OLD.to_addr,OLD.date_hdr,OLD.archived)
 IS NOT (NEW.mailbox_id,NEW.uid,NEW.size,NEW.flags,NEW.internal_date,NEW.file_path,NEW.message_id,
         NEW.subject,NEW.from_addr,NEW.to_addr,NEW.date_hdr,NEW.archived)
BEGIN
 UPDATE mapi_mailbox_status SET
  changed_us=max(changed_us+1,cast(unixepoch('subsec')*1000000 AS INTEGER)),
  deleted_total=deleted_total + CASE WHEN mailbox_id=OLD.mailbox_id AND OLD.mailbox_id<>NEW.mailbox_id THEN 1 ELSE 0 END
 WHERE mailbox_id IN (OLD.mailbox_id,NEW.mailbox_id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER tms_mapi_message_delete AFTER DELETE ON messages BEGIN
 UPDATE mapi_mailbox_status SET changed_us=max(changed_us+1,cast(unixepoch('subsec')*1000000 AS INTEGER)),
  deleted_total=deleted_total+1 WHERE mailbox_id=OLD.mailbox_id;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS tms_mapi_message_delete;
DROP TRIGGER IF EXISTS tms_mapi_message_update;
DROP TRIGGER IF EXISTS tms_mapi_message_insert;
DROP TRIGGER IF EXISTS tms_mapi_mailbox_create;
DROP TABLE IF EXISTS mapi_mailbox_status;
