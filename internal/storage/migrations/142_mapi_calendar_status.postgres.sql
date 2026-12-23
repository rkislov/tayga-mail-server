-- +goose Up
-- Folder synchronisation hints are independent of any one Outlook client.
-- Start a deletion baseline at provisioning, never infer deletions from reads.
CREATE TABLE mapi_calendar_status (
 calendar_id TEXT PRIMARY KEY REFERENCES calendars(id) ON DELETE CASCADE,
 changed_ms BIGINT NOT NULL,
 deleted_total BIGINT NOT NULL DEFAULT 0
);
INSERT INTO mapi_calendar_status(calendar_id,changed_ms)
 SELECT id, floor(extract(epoch FROM statement_timestamp())*1000)::bigint FROM calendars;

-- +goose StatementBegin
CREATE FUNCTION tms_mapi_calendar_status() RETURNS TRIGGER LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
DECLARE
 prior TEXT;
 current_id TEXT;
 stamp BIGINT := floor(extract(epoch FROM clock_timestamp())*1000)::bigint;
BEGIN
 IF TG_OP <> 'INSERT' AND OLD.component IN ('','VEVENT') THEN prior := OLD.calendar_id; END IF;
 IF TG_OP <> 'DELETE' AND NEW.component IN ('','VEVENT') THEN current_id := NEW.calendar_id; END IF;
 IF prior IS NOT NULL AND prior IS DISTINCT FROM current_id THEN
  INSERT INTO mapi_calendar_status(calendar_id,changed_ms,deleted_total)
   SELECT id,stamp,1 FROM calendars WHERE id=prior
   ON CONFLICT(calendar_id) DO UPDATE SET changed_ms=greatest(mapi_calendar_status.changed_ms+1,stamp),
    deleted_total=mapi_calendar_status.deleted_total+1;
 END IF;
 IF current_id IS NOT NULL THEN
  INSERT INTO mapi_calendar_status(calendar_id,changed_ms) VALUES(current_id,stamp)
   ON CONFLICT(calendar_id) DO UPDATE SET changed_ms=greatest(mapi_calendar_status.changed_ms+1,stamp);
 END IF;
 RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER tms_mapi_calendar_change AFTER INSERT OR UPDATE OR DELETE ON calendar_objects
 FOR EACH ROW EXECUTE FUNCTION tms_mapi_calendar_status();

-- +goose Down
DROP TRIGGER IF EXISTS tms_mapi_calendar_change ON calendar_objects;
DROP FUNCTION IF EXISTS tms_mapi_calendar_status();
DROP TABLE IF EXISTS mapi_calendar_status;
