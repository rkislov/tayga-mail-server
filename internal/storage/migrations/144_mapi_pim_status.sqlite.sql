-- +goose Up
-- Count changes to visible items, including moves and assignment changes.
CREATE TABLE mapi_task_status (
 user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
 changed_us BIGINT NOT NULL DEFAULT (CAST(unixepoch('subsec')*1000000 AS INTEGER)),
 deleted_total BIGINT NOT NULL DEFAULT 0
);
INSERT INTO mapi_task_status(user_id) SELECT id FROM users;
-- +goose StatementBegin
CREATE TRIGGER tms_mapi_task_create AFTER INSERT ON users BEGIN
 INSERT INTO mapi_task_status(user_id) VALUES(NEW.id);
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_mapi_task_insert AFTER INSERT ON tasks BEGIN
 UPDATE mapi_task_status SET changed_us=max(changed_us+1,CAST(unixepoch('subsec')*1000000 AS INTEGER))
 WHERE user_id IN (SELECT NEW.user_id UNION SELECT a.id FROM users a JOIN users o ON a.tenant_id=o.tenant_id
   WHERE o.id=NEW.user_id AND a.id=NEW.assignee_id AND a.enabled=TRUE AND o.enabled=TRUE
   AND NEW.assignment_state IN ('pending','accepted'));
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_mapi_task_update AFTER UPDATE ON tasks BEGIN
 UPDATE mapi_task_status SET changed_us=max(changed_us+1,CAST(unixepoch('subsec')*1000000 AS INTEGER)),
  deleted_total=deleted_total+CASE WHEN user_id IN (SELECT OLD.user_id UNION SELECT a.id FROM users a JOIN users o ON a.tenant_id=o.tenant_id
   WHERE o.id=OLD.user_id AND a.id=OLD.assignee_id AND a.enabled=TRUE AND o.enabled=TRUE
   AND OLD.assignment_state IN ('pending','accepted'))
   AND user_id NOT IN (SELECT NEW.user_id UNION SELECT a.id FROM users a JOIN users o ON a.tenant_id=o.tenant_id
   WHERE o.id=NEW.user_id AND a.id=NEW.assignee_id AND a.enabled=TRUE AND o.enabled=TRUE
   AND NEW.assignment_state IN ('pending','accepted')) THEN 1 ELSE 0 END
 WHERE user_id IN (SELECT OLD.user_id UNION SELECT a.id FROM users a JOIN users o ON a.tenant_id=o.tenant_id
   WHERE o.id=OLD.user_id AND a.id=OLD.assignee_id AND a.enabled=TRUE AND o.enabled=TRUE
   AND OLD.assignment_state IN ('pending','accepted')
  UNION SELECT NEW.user_id UNION SELECT a.id FROM users a JOIN users o ON a.tenant_id=o.tenant_id
   WHERE o.id=NEW.user_id AND a.id=NEW.assignee_id AND a.enabled=TRUE AND o.enabled=TRUE
   AND NEW.assignment_state IN ('pending','accepted'));
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_mapi_task_delete AFTER DELETE ON tasks BEGIN
 UPDATE mapi_task_status SET changed_us=max(changed_us+1,CAST(unixepoch('subsec')*1000000 AS INTEGER)), deleted_total=deleted_total+1
 WHERE user_id IN (SELECT OLD.user_id UNION SELECT a.id FROM users a JOIN users o ON a.tenant_id=o.tenant_id
   WHERE o.id=OLD.user_id AND a.id=OLD.assignee_id AND a.enabled=TRUE AND o.enabled=TRUE
   AND OLD.assignment_state IN ('pending','accepted'));
END;
-- +goose StatementEnd
CREATE TABLE mapi_note_status (
 folder_id TEXT PRIMARY KEY REFERENCES note_folders(id) ON DELETE CASCADE,
 changed_us BIGINT NOT NULL DEFAULT (CAST(unixepoch('subsec')*1000000 AS INTEGER)),
 deleted_total BIGINT NOT NULL DEFAULT 0
);
INSERT INTO mapi_note_status(folder_id) SELECT id FROM note_folders;
-- +goose StatementBegin
CREATE TRIGGER tms_mapi_note_create AFTER INSERT ON note_folders BEGIN
 INSERT INTO mapi_note_status(folder_id) VALUES(NEW.id);
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_mapi_note_insert AFTER INSERT ON note_items BEGIN
 UPDATE mapi_note_status SET changed_us=max(changed_us+1,CAST(unixepoch('subsec')*1000000 AS INTEGER))
 WHERE folder_id IN (SELECT NEW.folder_id WHERE NEW.archived=0);
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_mapi_note_update AFTER UPDATE ON note_items BEGIN
 UPDATE mapi_note_status SET changed_us=max(changed_us+1,CAST(unixepoch('subsec')*1000000 AS INTEGER)),
  deleted_total=deleted_total+CASE WHEN folder_id IN (SELECT OLD.folder_id WHERE OLD.archived=0)
   AND folder_id NOT IN (SELECT NEW.folder_id WHERE NEW.archived=0) THEN 1 ELSE 0 END
 WHERE folder_id IN (SELECT OLD.folder_id WHERE OLD.archived=0
  UNION SELECT NEW.folder_id WHERE NEW.archived=0);
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_mapi_note_delete AFTER DELETE ON note_items BEGIN
 UPDATE mapi_note_status SET changed_us=max(changed_us+1,CAST(unixepoch('subsec')*1000000 AS INTEGER)), deleted_total=deleted_total+1
 WHERE folder_id IN (SELECT OLD.folder_id WHERE OLD.archived=0);
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER IF EXISTS tms_mapi_task_create;
DROP TRIGGER IF EXISTS tms_mapi_task_insert;
DROP TRIGGER IF EXISTS tms_mapi_task_update;
DROP TRIGGER IF EXISTS tms_mapi_task_delete;
DROP TABLE IF EXISTS mapi_task_status;
DROP TRIGGER IF EXISTS tms_mapi_note_create;
DROP TRIGGER IF EXISTS tms_mapi_note_insert;
DROP TRIGGER IF EXISTS tms_mapi_note_update;
DROP TRIGGER IF EXISTS tms_mapi_note_delete;
DROP TABLE IF EXISTS mapi_note_status;
