-- +goose Up
ALTER TABLE sip_call_preferences ADD COLUMN forward_busy_user_id TEXT REFERENCES sip_extensions(user_id) ON DELETE SET NULL;
ALTER TABLE sip_call_preferences ADD COLUMN forward_no_answer_user_id TEXT REFERENCES sip_extensions(user_id) ON DELETE SET NULL;
CREATE INDEX sip_call_preferences_forward_busy ON sip_call_preferences(forward_busy_user_id);
CREATE INDEX sip_call_preferences_forward_no_answer ON sip_call_preferences(forward_no_answer_user_id);

-- +goose Down
DROP INDEX sip_call_preferences_forward_no_answer;
DROP INDEX sip_call_preferences_forward_busy;
ALTER TABLE sip_call_preferences DROP COLUMN forward_no_answer_user_id;
ALTER TABLE sip_call_preferences DROP COLUMN forward_busy_user_id;
