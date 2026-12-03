-- +goose Up
ALTER TABLE flowsync_states ADD COLUMN state_generation TEXT NOT NULL DEFAULT '';
ALTER TABLE flowsync_states ADD COLUMN state_version INTEGER NOT NULL DEFAULT 0;
UPDATE flowsync_states SET state_generation=lower(hex(randomblob(16)));
-- +goose StatementBegin
CREATE TRIGGER tms_sync_version_insert AFTER INSERT ON flowsync_states BEGIN
 UPDATE flowsync_states SET state_generation=lower(hex(randomblob(16))),state_version=0
 WHERE user_id=NEW.user_id AND client_id=NEW.client_id AND collection_id=NEW.collection_id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_sync_version_update AFTER UPDATE OF user_id,client_id,collection_id,state,snapshot_id,response_id ON flowsync_states
 WHEN OLD.user_id IS NOT NEW.user_id OR OLD.client_id IS NOT NEW.client_id OR OLD.collection_id IS NOT NEW.collection_id OR OLD.state IS NOT NEW.state OR OLD.snapshot_id IS NOT NEW.snapshot_id OR OLD.response_id IS NOT NEW.response_id
BEGIN
 UPDATE flowsync_states SET state_generation=CASE WHEN OLD.state_generation='' THEN lower(hex(randomblob(16))) ELSE OLD.state_generation END,state_version=OLD.state_version+1
 WHERE user_id=NEW.user_id AND client_id=NEW.client_id AND collection_id=NEW.collection_id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_sync_blob_insert AFTER INSERT ON flowsync_state_blobs
BEGIN
 UPDATE flowsync_states SET state_version=state_version+1 WHERE snapshot_id IN (NEW.id) OR response_id IN (NEW.id);
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_sync_blob_update AFTER UPDATE OF id,user_id,collection_id,data,raw_bytes ON flowsync_state_blobs WHEN OLD.id IS NOT NEW.id OR OLD.user_id IS NOT NEW.user_id OR OLD.collection_id IS NOT NEW.collection_id OR OLD.data IS NOT NEW.data OR OLD.raw_bytes IS NOT NEW.raw_bytes
BEGIN
 UPDATE flowsync_states SET state_version=state_version+1 WHERE snapshot_id IN (OLD.id,NEW.id) OR response_id IN (OLD.id,NEW.id);
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_sync_blob_delete AFTER DELETE ON flowsync_state_blobs
BEGIN
 UPDATE flowsync_states SET state_version=state_version+1 WHERE snapshot_id IN (OLD.id) OR response_id IN (OLD.id);
END;
-- +goose StatementEnd
-- +goose Down
DROP TRIGGER tms_sync_blob_insert;
DROP TRIGGER tms_sync_blob_update;
DROP TRIGGER tms_sync_blob_delete;
DROP TRIGGER tms_sync_version_update;
DROP TRIGGER tms_sync_version_insert;
ALTER TABLE flowsync_states DROP COLUMN state_version;
ALTER TABLE flowsync_states DROP COLUMN state_generation;
