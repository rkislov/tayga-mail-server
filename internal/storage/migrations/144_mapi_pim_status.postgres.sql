-- +goose Up
-- Count changes to visible items, including moves and assignment changes.
LOCK TABLE users, tasks, note_folders, note_items IN SHARE ROW EXCLUSIVE MODE;
CREATE TABLE mapi_task_status (
 user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
 changed_us BIGINT NOT NULL DEFAULT (floor(extract(epoch FROM clock_timestamp())*1000000)::bigint),
 deleted_total BIGINT NOT NULL DEFAULT 0
);
INSERT INTO mapi_task_status(user_id) SELECT id FROM users;
-- +goose StatementBegin
CREATE FUNCTION tms_mapi_task_status() RETURNS TRIGGER LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
DECLARE
 prior TEXT[] := ARRAY[]::TEXT[];
 current_ids TEXT[] := ARRAY[]::TEXT[];
BEGIN
 IF TG_TABLE_NAME = 'users' THEN
  INSERT INTO mapi_task_status(user_id) VALUES(NEW.id);
  RETURN NULL;
 END IF;
 IF TG_OP='UPDATE' AND NEW IS NOT DISTINCT FROM OLD THEN RETURN NULL; END IF;
 IF TG_OP<>'INSERT' THEN
  prior := ARRAY(SELECT OLD.user_id UNION SELECT a.id FROM users a JOIN users o ON a.tenant_id=o.tenant_id
   WHERE o.id=OLD.user_id AND a.id=OLD.assignee_id AND a.enabled=TRUE AND o.enabled=TRUE
   AND OLD.assignment_state IN ('pending','accepted'));
 END IF;
 IF TG_OP<>'DELETE' THEN
  current_ids := ARRAY(SELECT NEW.user_id UNION SELECT a.id FROM users a JOIN users o ON a.tenant_id=o.tenant_id
   WHERE o.id=NEW.user_id AND a.id=NEW.assignee_id AND a.enabled=TRUE AND o.enabled=TRUE
   AND NEW.assignment_state IN ('pending','accepted'));
 END IF;
 PERFORM user_id FROM mapi_task_status WHERE user_id=ANY(prior || current_ids) ORDER BY user_id FOR UPDATE;
 UPDATE mapi_task_status SET changed_us=greatest(changed_us+1,floor(extract(epoch FROM clock_timestamp())*1000000)::bigint),
  deleted_total=deleted_total+CASE WHEN user_id=ANY(prior) AND NOT (user_id=ANY(current_ids)) THEN 1 ELSE 0 END
 WHERE user_id=ANY(prior || current_ids);
 RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER tms_mapi_task_create AFTER INSERT ON users
 FOR EACH ROW EXECUTE FUNCTION tms_mapi_task_status();
CREATE TRIGGER tms_mapi_task_change AFTER INSERT OR UPDATE OR DELETE ON tasks
 FOR EACH ROW EXECUTE FUNCTION tms_mapi_task_status();

CREATE TABLE mapi_note_status (
 folder_id TEXT PRIMARY KEY REFERENCES note_folders(id) ON DELETE CASCADE,
 changed_us BIGINT NOT NULL DEFAULT (floor(extract(epoch FROM clock_timestamp())*1000000)::bigint),
 deleted_total BIGINT NOT NULL DEFAULT 0
);
INSERT INTO mapi_note_status(folder_id) SELECT id FROM note_folders;
-- +goose StatementBegin
CREATE FUNCTION tms_mapi_note_status() RETURNS TRIGGER LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
DECLARE
 prior TEXT[] := ARRAY[]::TEXT[];
 current_ids TEXT[] := ARRAY[]::TEXT[];
BEGIN
 IF TG_TABLE_NAME = 'note_folders' THEN
  INSERT INTO mapi_note_status(folder_id) VALUES(NEW.id);
  RETURN NULL;
 END IF;
 IF TG_OP='UPDATE' AND NEW IS NOT DISTINCT FROM OLD THEN RETURN NULL; END IF;
 IF TG_OP<>'INSERT' THEN
  prior := ARRAY(SELECT OLD.folder_id WHERE OLD.archived=0);
 END IF;
 IF TG_OP<>'DELETE' THEN
  current_ids := ARRAY(SELECT NEW.folder_id WHERE NEW.archived=0);
 END IF;
 PERFORM folder_id FROM mapi_note_status WHERE folder_id=ANY(prior || current_ids) ORDER BY folder_id FOR UPDATE;
 UPDATE mapi_note_status SET changed_us=greatest(changed_us+1,floor(extract(epoch FROM clock_timestamp())*1000000)::bigint),
  deleted_total=deleted_total+CASE WHEN folder_id=ANY(prior) AND NOT (folder_id=ANY(current_ids)) THEN 1 ELSE 0 END
 WHERE folder_id=ANY(prior || current_ids);
 RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER tms_mapi_note_create AFTER INSERT ON note_folders
 FOR EACH ROW EXECUTE FUNCTION tms_mapi_note_status();
CREATE TRIGGER tms_mapi_note_change AFTER INSERT OR UPDATE OR DELETE ON note_items
 FOR EACH ROW EXECUTE FUNCTION tms_mapi_note_status();


-- +goose Down
DROP TRIGGER IF EXISTS tms_mapi_task_change ON tasks;
DROP TRIGGER IF EXISTS tms_mapi_task_create ON users;
DROP FUNCTION IF EXISTS tms_mapi_task_status();
DROP TABLE IF EXISTS mapi_task_status;
DROP TRIGGER IF EXISTS tms_mapi_note_change ON note_items;
DROP TRIGGER IF EXISTS tms_mapi_note_create ON note_folders;
DROP FUNCTION IF EXISTS tms_mapi_note_status();
DROP TABLE IF EXISTS mapi_note_status;
