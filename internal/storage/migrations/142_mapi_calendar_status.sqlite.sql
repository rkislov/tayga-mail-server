-- +goose Up
CREATE TABLE mapi_calendar_status (
 calendar_id TEXT PRIMARY KEY REFERENCES calendars(id) ON DELETE CASCADE,
 changed_ms INTEGER NOT NULL,
 deleted_total INTEGER NOT NULL DEFAULT 0
);
INSERT INTO mapi_calendar_status(calendar_id,changed_ms)
 SELECT id,cast(unixepoch('subsec')*1000 AS INTEGER) FROM calendars;

-- +goose StatementBegin
CREATE TRIGGER tms_mapi_calendar_insert AFTER INSERT ON calendar_objects
WHEN NEW.component IN ('','VEVENT') BEGIN
 INSERT INTO mapi_calendar_status(calendar_id,changed_ms) VALUES(NEW.calendar_id,cast(unixepoch('subsec')*1000 AS INTEGER))
 ON CONFLICT(calendar_id) DO UPDATE SET changed_ms=max(changed_ms+1,excluded.changed_ms);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER tms_mapi_calendar_update AFTER UPDATE ON calendar_objects BEGIN
 INSERT INTO mapi_calendar_status(calendar_id,changed_ms,deleted_total)
 SELECT OLD.calendar_id,cast(unixepoch('subsec')*1000 AS INTEGER),1
 WHERE OLD.component IN ('','VEVENT') AND (NEW.calendar_id <> OLD.calendar_id OR NEW.component NOT IN ('','VEVENT'))
 ON CONFLICT(calendar_id) DO UPDATE SET changed_ms=max(changed_ms+1,excluded.changed_ms),deleted_total=deleted_total+1;
 INSERT INTO mapi_calendar_status(calendar_id,changed_ms)
 SELECT NEW.calendar_id,cast(unixepoch('subsec')*1000 AS INTEGER) WHERE NEW.component IN ('','VEVENT')
 ON CONFLICT(calendar_id) DO UPDATE SET changed_ms=max(changed_ms+1,excluded.changed_ms);
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER tms_mapi_calendar_delete AFTER DELETE ON calendar_objects
WHEN OLD.component IN ('','VEVENT') BEGIN
 INSERT INTO mapi_calendar_status(calendar_id,changed_ms,deleted_total)
 SELECT id,cast(unixepoch('subsec')*1000 AS INTEGER),1 FROM calendars WHERE id=OLD.calendar_id
 ON CONFLICT(calendar_id) DO UPDATE SET changed_ms=max(changed_ms+1,excluded.changed_ms),deleted_total=deleted_total+1;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS tms_mapi_calendar_insert;
DROP TRIGGER IF EXISTS tms_mapi_calendar_update;
DROP TRIGGER IF EXISTS tms_mapi_calendar_delete;
DROP TABLE IF EXISTS mapi_calendar_status;
