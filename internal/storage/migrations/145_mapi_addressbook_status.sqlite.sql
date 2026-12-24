-- +goose Up
CREATE TABLE mapi_addressbook_status (
 addressbook_id TEXT PRIMARY KEY REFERENCES addressbooks(id) ON DELETE CASCADE,
 changed_us INTEGER NOT NULL DEFAULT (cast(unixepoch('subsec')*1000000 AS INTEGER)),
 deleted_total INTEGER NOT NULL DEFAULT 0
);
INSERT INTO mapi_addressbook_status(addressbook_id) SELECT id FROM addressbooks;

-- +goose StatementBegin
CREATE TRIGGER tms_mapi_addressbook_create AFTER INSERT ON addressbooks BEGIN
 INSERT INTO mapi_addressbook_status(addressbook_id) VALUES(NEW.id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER tms_mapi_contact_insert AFTER INSERT ON address_objects BEGIN
 UPDATE mapi_addressbook_status SET changed_us=max(changed_us+1,cast(unixepoch('subsec')*1000000 AS INTEGER))
 WHERE addressbook_id=NEW.addressbook_id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER tms_mapi_contact_update AFTER UPDATE ON address_objects
WHEN (OLD.id,OLD.addressbook_id,OLD.uid,OLD.href_name,OLD.etag,OLD.data,OLD.size,OLD.updated_at)
 IS NOT (NEW.id,NEW.addressbook_id,NEW.uid,NEW.href_name,NEW.etag,NEW.data,NEW.size,NEW.updated_at)
BEGIN
 UPDATE mapi_addressbook_status SET
  changed_us=max(changed_us+1,cast(unixepoch('subsec')*1000000 AS INTEGER)),
  deleted_total=deleted_total + CASE WHEN addressbook_id=OLD.addressbook_id AND OLD.addressbook_id<>NEW.addressbook_id THEN 1 ELSE 0 END
 WHERE addressbook_id IN (OLD.addressbook_id,NEW.addressbook_id);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER tms_mapi_contact_delete AFTER DELETE ON address_objects BEGIN
 UPDATE mapi_addressbook_status SET changed_us=max(changed_us+1,cast(unixepoch('subsec')*1000000 AS INTEGER)),
  deleted_total=deleted_total+1 WHERE addressbook_id=OLD.addressbook_id;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS tms_mapi_contact_delete;
DROP TRIGGER IF EXISTS tms_mapi_contact_update;
DROP TRIGGER IF EXISTS tms_mapi_contact_insert;
DROP TRIGGER IF EXISTS tms_mapi_addressbook_create;
DROP TABLE IF EXISTS mapi_addressbook_status;
