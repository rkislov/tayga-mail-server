-- +goose Up
ALTER TABLE sip_queue_callbacks ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sip_queue_callbacks ADD COLUMN max_attempts INTEGER NOT NULL DEFAULT 1;
ALTER TABLE sip_queue_callbacks ADD COLUMN retry_seconds INTEGER NOT NULL DEFAULT 60;
ALTER TABLE sip_queue_callbacks ADD COLUMN next_ms BIGINT NOT NULL DEFAULT 0;
ALTER TABLE sip_queue_callbacks ADD COLUMN parent_id TEXT NOT NULL DEFAULT '';
UPDATE sip_queue_callbacks SET attempts=1 WHERE status IN ('completed','dialing');
CREATE UNIQUE INDEX sip_queue_callback_redial ON sip_queue_callbacks(tenant_id,parent_id) WHERE parent_id<>'';
-- +goose Down
DROP INDEX sip_queue_callback_redial;
ALTER TABLE sip_queue_callbacks DROP COLUMN parent_id;
ALTER TABLE sip_queue_callbacks DROP COLUMN next_ms;
ALTER TABLE sip_queue_callbacks DROP COLUMN retry_seconds;
ALTER TABLE sip_queue_callbacks DROP COLUMN max_attempts;
ALTER TABLE sip_queue_callbacks DROP COLUMN attempts;
