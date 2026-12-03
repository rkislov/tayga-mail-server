-- +goose Up
ALTER TABLE flowsync_states ADD COLUMN state_generation TEXT NOT NULL DEFAULT '';
ALTER TABLE flowsync_states ADD COLUMN state_version BIGINT NOT NULL DEFAULT 0;
UPDATE flowsync_states SET state_generation=md5(random()::text || clock_timestamp()::text);
-- +goose StatementBegin
CREATE FUNCTION tms_sync_state_version() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='INSERT' THEN
  NEW.state_generation:=md5(random()::text || clock_timestamp()::text);
  NEW.state_version:=0;
 ELSE
  NEW.state_generation:=CASE WHEN OLD.state_generation='' THEN md5(random()::text || clock_timestamp()::text) ELSE OLD.state_generation END;
  NEW.state_version:=OLD.state_version+1;
 END IF;
 RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER tms_sync_version_insert BEFORE INSERT ON flowsync_states FOR EACH ROW EXECUTE FUNCTION tms_sync_state_version();
CREATE TRIGGER tms_sync_version_update BEFORE UPDATE OF user_id,client_id,collection_id,state,snapshot_id,response_id ON flowsync_states FOR EACH ROW
 WHEN (ROW(OLD.user_id,OLD.client_id,OLD.collection_id,OLD.state,OLD.snapshot_id,OLD.response_id) IS DISTINCT FROM ROW(NEW.user_id,NEW.client_id,NEW.collection_id,NEW.state,NEW.snapshot_id,NEW.response_id)) EXECUTE FUNCTION tms_sync_state_version();
-- +goose StatementBegin
CREATE FUNCTION tms_sync_blob_version() RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE old_id TEXT; new_id TEXT;
BEGIN
 IF TG_OP='TRUNCATE' THEN UPDATE flowsync_states SET state_version=state_version+1; RETURN NULL; END IF;
 IF TG_OP<>'INSERT' THEN old_id:=OLD.id; END IF;
 IF TG_OP<>'DELETE' THEN new_id:=NEW.id; END IF;
 UPDATE flowsync_states SET state_version=state_version+1
 WHERE snapshot_id IN (old_id,new_id) OR response_id IN (old_id,new_id);
 RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER tms_sync_blob_insert AFTER INSERT ON flowsync_state_blobs FOR EACH ROW EXECUTE FUNCTION tms_sync_blob_version();
CREATE TRIGGER tms_sync_blob_delete AFTER DELETE ON flowsync_state_blobs FOR EACH ROW EXECUTE FUNCTION tms_sync_blob_version();
CREATE TRIGGER tms_sync_blob_update AFTER UPDATE OF id,user_id,collection_id,data,raw_bytes ON flowsync_state_blobs FOR EACH ROW
 WHEN (ROW(OLD.id,OLD.user_id,OLD.collection_id,OLD.data,OLD.raw_bytes) IS DISTINCT FROM ROW(NEW.id,NEW.user_id,NEW.collection_id,NEW.data,NEW.raw_bytes)) EXECUTE FUNCTION tms_sync_blob_version();
CREATE TRIGGER tms_sync_blob_truncate AFTER TRUNCATE ON flowsync_state_blobs FOR EACH STATEMENT EXECUTE FUNCTION tms_sync_blob_version();
-- +goose StatementBegin
DO $bind$
DECLARE schema_name TEXT:=current_schema();
BEGIN
 EXECUTE format('ALTER FUNCTION %I.tms_sync_state_version() SET search_path TO pg_catalog,%I,pg_temp',schema_name,schema_name);
 EXECUTE format('ALTER FUNCTION %I.tms_sync_blob_version() SET search_path TO pg_catalog,%I,pg_temp',schema_name,schema_name);
END;
$bind$;
-- +goose StatementEnd
-- +goose Down
DROP TRIGGER tms_sync_blob_truncate ON flowsync_state_blobs;
DROP TRIGGER tms_sync_blob_update ON flowsync_state_blobs;
DROP TRIGGER tms_sync_blob_delete ON flowsync_state_blobs;
DROP TRIGGER tms_sync_blob_insert ON flowsync_state_blobs;
DROP TRIGGER tms_sync_version_update ON flowsync_states;
DROP TRIGGER tms_sync_version_insert ON flowsync_states;
DROP FUNCTION tms_sync_blob_version();
DROP FUNCTION tms_sync_state_version();
ALTER TABLE flowsync_states DROP COLUMN state_version;
ALTER TABLE flowsync_states DROP COLUMN state_generation;
