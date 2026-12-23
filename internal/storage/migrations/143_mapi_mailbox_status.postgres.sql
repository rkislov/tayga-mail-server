-- +goose Up
-- One row per mailbox, independent of the number of messages or clients.
-- Keep the baseline and trigger installation atomic with respect to delivery.
LOCK TABLE mailboxes, messages IN SHARE ROW EXCLUSIVE MODE;
CREATE TABLE mapi_mailbox_status (
 mailbox_id TEXT PRIMARY KEY REFERENCES mailboxes(id) ON DELETE CASCADE,
 changed_us BIGINT NOT NULL DEFAULT (floor(extract(epoch FROM clock_timestamp()) * 1000000)::bigint),
 deleted_total BIGINT NOT NULL DEFAULT 0
);
INSERT INTO mapi_mailbox_status(mailbox_id) SELECT id FROM mailboxes;

-- +goose StatementBegin
CREATE FUNCTION tms_mapi_mailbox_status() RETURNS TRIGGER LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
DECLARE
 prior TEXT;
 current_id TEXT;
BEGIN
 IF TG_TABLE_NAME = 'mailboxes' THEN
  INSERT INTO mapi_mailbox_status(mailbox_id) VALUES(NEW.id);
  RETURN NULL;
 END IF;
 IF TG_OP = 'UPDATE' AND NEW IS NOT DISTINCT FROM OLD THEN RETURN NULL; END IF;
 IF TG_OP <> 'INSERT' THEN prior := OLD.mailbox_id; END IF;
 IF TG_OP <> 'DELETE' THEN current_id := NEW.mailbox_id; END IF;
 -- Lock both status rows in a stable order for opposite moves.
 IF prior IS NOT NULL AND current_id IS NOT NULL AND prior <> current_id THEN
  PERFORM mailbox_id FROM mapi_mailbox_status WHERE mailbox_id IN (prior,current_id) ORDER BY mailbox_id FOR UPDATE;
 END IF;
 UPDATE mapi_mailbox_status SET
  changed_us=greatest(changed_us+1,floor(extract(epoch FROM clock_timestamp())*1000000)::bigint),
  deleted_total=deleted_total + CASE WHEN mailbox_id=prior AND prior IS DISTINCT FROM current_id THEN 1 ELSE 0 END
 WHERE mailbox_id IN (prior,current_id);
 RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER tms_mapi_mailbox_create AFTER INSERT ON mailboxes
 FOR EACH ROW EXECUTE FUNCTION tms_mapi_mailbox_status();
CREATE TRIGGER tms_mapi_message_change AFTER INSERT OR UPDATE OR DELETE ON messages
 FOR EACH ROW EXECUTE FUNCTION tms_mapi_mailbox_status();

-- +goose Down
DROP TRIGGER IF EXISTS tms_mapi_message_change ON messages;
DROP TRIGGER IF EXISTS tms_mapi_mailbox_create ON mailboxes;
DROP FUNCTION IF EXISTS tms_mapi_mailbox_status();
DROP TABLE IF EXISTS mapi_mailbox_status;
