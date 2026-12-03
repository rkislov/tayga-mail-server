-- +goose Up
CREATE TABLE calendar_ping_revisions (
 id TEXT PRIMARY KEY,
 generation TEXT NOT NULL DEFAULT (lower(hex(randomblob(16)))),
 revision INTEGER NOT NULL DEFAULT 0
);
INSERT INTO calendar_ping_revisions(id) SELECT 'calendar:' || id FROM calendars;
INSERT INTO calendar_ping_revisions(id) SELECT 'user:' || id FROM users;
INSERT INTO calendar_ping_revisions(id) SELECT 'graph:' || id FROM users;
INSERT INTO calendar_ping_revisions(id) SELECT 'invite:' || id FROM calendar_invites;
CREATE INDEX calendar_invites_object_ping ON calendar_invites(calendar_object_id);
-- +goose StatementBegin
CREATE TRIGGER tms_ping_calendar_objects_insert AFTER INSERT ON calendar_objects BEGIN
INSERT INTO calendar_ping_revisions(id,revision) SELECT DISTINCT 'graph:' || user_id,1 FROM calendars WHERE id IN (NEW.calendar_id) ON CONFLICT(id) DO UPDATE SET revision=revision+1;
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'calendar:' || NEW.calendar_id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_ping_calendar_objects_update AFTER UPDATE ON calendar_objects BEGIN
INSERT INTO calendar_ping_revisions(id,revision) SELECT DISTINCT 'graph:' || user_id,1 FROM calendars WHERE id IN (OLD.calendar_id,NEW.calendar_id) AND (OLD.uid IS NOT NEW.uid OR OLD.calendar_id IS NOT NEW.calendar_id) ON CONFLICT(id) DO UPDATE SET revision=revision+1;
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'calendar:' || OLD.calendar_id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'calendar:' || NEW.calendar_id,1 WHERE NEW.calendar_id IS NOT OLD.calendar_id ON CONFLICT(id) DO UPDATE SET revision=revision+1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_ping_calendar_objects_delete AFTER DELETE ON calendar_objects BEGIN
INSERT INTO calendar_ping_revisions(id,revision) SELECT DISTINCT 'graph:' || user_id,1 FROM calendars WHERE id IN (OLD.calendar_id) ON CONFLICT(id) DO UPDATE SET revision=revision+1;
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'calendar:' || OLD.calendar_id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_ping_calendar_acl_insert AFTER INSERT ON calendar_acl BEGIN
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'calendar:' || NEW.calendar_id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_ping_calendar_acl_update AFTER UPDATE ON calendar_acl BEGIN
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'calendar:' || OLD.calendar_id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'calendar:' || NEW.calendar_id,1 WHERE NEW.calendar_id IS NOT OLD.calendar_id ON CONFLICT(id) DO UPDATE SET revision=revision+1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_ping_calendar_acl_delete AFTER DELETE ON calendar_acl BEGIN
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'calendar:' || OLD.calendar_id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_ping_calendar_invites_insert AFTER INSERT ON calendar_invites BEGIN
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'graph:' || NEW.attendee_user_id,1 WHERE NEW.attendee_user_id IS NOT NULL ON CONFLICT(id) DO UPDATE SET revision=revision+1;
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'invite:' || NEW.id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_ping_calendar_invites_update AFTER UPDATE ON calendar_invites BEGIN
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'graph:' || OLD.attendee_user_id,1 WHERE OLD.attendee_user_id IS NOT NULL ON CONFLICT(id) DO UPDATE SET revision=revision+1;
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'graph:' || NEW.attendee_user_id,1 WHERE NEW.attendee_user_id IS NOT NULL ON CONFLICT(id) DO UPDATE SET revision=revision+1;
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'invite:' || OLD.id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'invite:' || NEW.id,1 WHERE NEW.id IS NOT OLD.id ON CONFLICT(id) DO UPDATE SET revision=revision+1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_ping_calendar_invites_delete AFTER DELETE ON calendar_invites BEGIN
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'graph:' || OLD.attendee_user_id,1 WHERE OLD.attendee_user_id IS NOT NULL ON CONFLICT(id) DO UPDATE SET revision=revision+1;
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'invite:' || OLD.id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_ping_attachments_insert AFTER INSERT ON calendar_attachments BEGIN
INSERT INTO calendar_ping_revisions(id,revision) SELECT DISTINCT 'calendar:' || calendar_id,1 FROM calendar_objects WHERE id IN (NEW.calendar_object_id) ON CONFLICT(id) DO UPDATE SET revision=revision+1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_ping_attachments_update AFTER UPDATE ON calendar_attachments BEGIN
INSERT INTO calendar_ping_revisions(id,revision) SELECT DISTINCT 'calendar:' || calendar_id,1 FROM calendar_objects WHERE id IN (OLD.calendar_object_id,NEW.calendar_object_id) ON CONFLICT(id) DO UPDATE SET revision=revision+1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_ping_attachments_delete AFTER DELETE ON calendar_attachments BEGIN
INSERT INTO calendar_ping_revisions(id,revision) SELECT DISTINCT 'calendar:' || calendar_id,1 FROM calendar_objects WHERE id IN (OLD.calendar_object_id) ON CONFLICT(id) DO UPDATE SET revision=revision+1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_ping_calendars_insert AFTER INSERT ON calendars BEGIN
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'graph:' || NEW.user_id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'calendar:' || NEW.id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_ping_calendars_delete AFTER DELETE ON calendars BEGIN
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'graph:' || OLD.user_id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'calendar:' || OLD.id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_ping_calendars_identity AFTER UPDATE OF user_id,id ON calendars WHEN OLD.user_id IS NOT NEW.user_id OR OLD.id IS NOT NEW.id BEGIN
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'graph:' || OLD.user_id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'graph:' || NEW.user_id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'calendar:' || OLD.id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'calendar:' || NEW.id,1 WHERE NEW.id IS NOT OLD.id ON CONFLICT(id) DO UPDATE SET revision=revision+1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_ping_users_insert AFTER INSERT ON users BEGIN
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'graph:' || NEW.id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'user:' || NEW.id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_ping_users_delete AFTER DELETE ON users BEGIN
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'graph:' || OLD.id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'user:' || OLD.id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER tms_ping_users_identity AFTER UPDATE OF email,enabled,id ON users WHEN OLD.email IS NOT NEW.email OR OLD.enabled IS NOT NEW.enabled OR OLD.id IS NOT NEW.id BEGIN
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'user:' || OLD.id,1 WHERE 1 ON CONFLICT(id) DO UPDATE SET revision=revision+1;
INSERT INTO calendar_ping_revisions(id,revision) SELECT 'user:' || NEW.id,1 WHERE NEW.id IS NOT OLD.id ON CONFLICT(id) DO UPDATE SET revision=revision+1;
END;
-- +goose StatementEnd
-- +goose Down
DROP TRIGGER tms_ping_calendar_objects_insert;
DROP TRIGGER tms_ping_calendar_objects_update;
DROP TRIGGER tms_ping_calendar_objects_delete;
DROP TRIGGER tms_ping_calendar_acl_insert;
DROP TRIGGER tms_ping_calendar_acl_update;
DROP TRIGGER tms_ping_calendar_acl_delete;
DROP TRIGGER tms_ping_calendar_invites_insert;
DROP TRIGGER tms_ping_calendar_invites_update;
DROP TRIGGER tms_ping_calendar_invites_delete;
DROP TRIGGER tms_ping_attachments_insert;
DROP TRIGGER tms_ping_attachments_update;
DROP TRIGGER tms_ping_attachments_delete;
DROP TRIGGER tms_ping_calendars_insert;
DROP TRIGGER tms_ping_calendars_delete;
DROP TRIGGER tms_ping_calendars_identity;
DROP TRIGGER tms_ping_users_insert;
DROP TRIGGER tms_ping_users_delete;
DROP TRIGGER tms_ping_users_identity;
DROP INDEX calendar_invites_object_ping;
DROP TABLE calendar_ping_revisions;
