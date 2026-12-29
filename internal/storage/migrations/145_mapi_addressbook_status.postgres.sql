-- +goose Up
-- One row per addressbook, independent of the number of contacts or clients.
-- Keep the baseline and trigger installation atomic with respect to contact updates.
LOCK TABLE addressbooks, address_objects IN SHARE ROW EXCLUSIVE MODE;
CREATE TABLE mapi_addressbook_status (
 addressbook_id TEXT PRIMARY KEY REFERENCES addressbooks(id) ON DELETE CASCADE,
 changed_us BIGINT NOT NULL DEFAULT (floor(extract(epoch FROM clock_timestamp()) * 1000000)::bigint),
 deleted_total BIGINT NOT NULL DEFAULT 0
);
INSERT INTO mapi_addressbook_status(addressbook_id) SELECT id FROM addressbooks;

-- +goose StatementBegin
CREATE FUNCTION tms_mapi_addressbook_status() RETURNS TRIGGER LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
DECLARE
 prior TEXT;
 current_id TEXT;
BEGIN
 IF TG_TABLE_NAME = 'addressbooks' THEN
  INSERT INTO mapi_addressbook_status(addressbook_id) VALUES(NEW.id);
  RETURN NULL;
 END IF;
 IF TG_OP = 'UPDATE' AND NEW IS NOT DISTINCT FROM OLD THEN RETURN NULL; END IF;
 IF TG_OP <> 'INSERT' THEN prior := OLD.addressbook_id; END IF;
 IF TG_OP <> 'DELETE' THEN current_id := NEW.addressbook_id; END IF;
 -- Lock both status rows in a stable order for opposite moves.
 IF prior IS NOT NULL AND current_id IS NOT NULL AND prior <> current_id THEN
  PERFORM addressbook_id FROM mapi_addressbook_status WHERE addressbook_id IN (prior,current_id) ORDER BY addressbook_id FOR UPDATE;
 END IF;
 UPDATE mapi_addressbook_status SET
  changed_us=greatest(changed_us+1,floor(extract(epoch FROM clock_timestamp())*1000000)::bigint),
  deleted_total=deleted_total + CASE WHEN addressbook_id=prior AND prior IS DISTINCT FROM current_id THEN 1 ELSE 0 END
 WHERE addressbook_id IN (prior,current_id);
 RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER tms_mapi_addressbook_create AFTER INSERT ON addressbooks
 FOR EACH ROW EXECUTE FUNCTION tms_mapi_addressbook_status();
CREATE TRIGGER tms_mapi_contact_change AFTER INSERT OR UPDATE OR DELETE ON address_objects
 FOR EACH ROW EXECUTE FUNCTION tms_mapi_addressbook_status();

-- +goose Down
DROP TRIGGER IF EXISTS tms_mapi_contact_change ON address_objects;
DROP TRIGGER IF EXISTS tms_mapi_addressbook_create ON addressbooks;
DROP FUNCTION IF EXISTS tms_mapi_addressbook_status();
DROP TABLE IF EXISTS mapi_addressbook_status;
