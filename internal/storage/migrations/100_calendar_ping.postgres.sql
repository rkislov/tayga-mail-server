-- +goose Up
CREATE TABLE calendar_ping_revisions (
 id TEXT PRIMARY KEY,
 generation TEXT NOT NULL DEFAULT md5(random()::text || clock_timestamp()::text),
 revision BIGINT NOT NULL DEFAULT 0
);
INSERT INTO calendar_ping_revisions(id) SELECT 'calendar:' || id FROM calendars;
INSERT INTO calendar_ping_revisions(id) SELECT 'user:' || id FROM users;
INSERT INTO calendar_ping_revisions(id) SELECT 'graph:' || id FROM users;
INSERT INTO calendar_ping_revisions(id) SELECT 'invite:' || id FROM calendar_invites;
CREATE INDEX calendar_invites_object_ping ON calendar_invites(calendar_object_id);
-- +goose StatementBegin
CREATE FUNCTION tms_calendar_ping_touch(key TEXT) RETURNS VOID LANGUAGE SQL SET search_path FROM CURRENT AS $$
 INSERT INTO calendar_ping_revisions(id,revision) VALUES (key,1)
 ON CONFLICT(id) DO UPDATE SET revision=calendar_ping_revisions.revision+1;
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION tms_calendar_ping_change() RETURNS TRIGGER LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
DECLARE old_key TEXT; new_key TEXT; cal_id TEXT; graph_keys TEXT[]:=ARRAY[]::TEXT[];
BEGIN
 IF TG_OP='TRUNCATE' THEN UPDATE calendar_ping_revisions SET revision=revision+1; RETURN NULL; END IF;
 IF TG_TABLE_NAME='calendar_objects' THEN
  IF TG_OP='INSERT' THEN
   SELECT ARRAY['graph:' || user_id] INTO graph_keys FROM calendars WHERE id=NEW.calendar_id;
  ELSIF TG_OP='DELETE' THEN
   SELECT ARRAY['graph:' || user_id] INTO graph_keys FROM calendars WHERE id=OLD.calendar_id;
  ELSIF NEW.uid IS DISTINCT FROM OLD.uid OR NEW.calendar_id IS DISTINCT FROM OLD.calendar_id THEN
   SELECT array_agg('graph:' || user_id) INTO graph_keys FROM calendars WHERE id IN (OLD.calendar_id,NEW.calendar_id);
  END IF;
 ELSIF TG_TABLE_NAME='calendar_invites' THEN
  IF TG_OP<>'INSERT' THEN graph_keys:=array_append(graph_keys,'graph:' || OLD.attendee_user_id); END IF;
  IF TG_OP<>'DELETE' THEN graph_keys:=array_append(graph_keys,'graph:' || NEW.attendee_user_id); END IF;
 ELSIF TG_TABLE_NAME='calendars' THEN
  IF TG_OP<>'INSERT' THEN graph_keys:=array_append(graph_keys,'graph:' || OLD.user_id); END IF;
  IF TG_OP<>'DELETE' THEN graph_keys:=array_append(graph_keys,'graph:' || NEW.user_id); END IF;
 ELSIF TG_TABLE_NAME='users' AND TG_OP IN ('INSERT','DELETE') THEN
  IF TG_OP='INSERT' THEN graph_keys:=array_append(graph_keys,'graph:' || NEW.id);
  ELSE graph_keys:=array_append(graph_keys,'graph:' || OLD.id); END IF;
 END IF;
 IF TG_TABLE_NAME='calendar_objects' OR TG_TABLE_NAME='calendar_acl' THEN
  IF TG_OP<>'INSERT' THEN old_key:='calendar:' || OLD.calendar_id; END IF;
  IF TG_OP<>'DELETE' THEN new_key:='calendar:' || NEW.calendar_id; END IF;
 ELSIF TG_TABLE_NAME='calendar_attachments' THEN
  IF TG_OP<>'INSERT' THEN SELECT 'calendar:' || calendar_id INTO old_key FROM calendar_objects WHERE id=OLD.calendar_object_id; END IF;
  IF TG_OP<>'DELETE' THEN SELECT 'calendar:' || calendar_id INTO new_key FROM calendar_objects WHERE id=NEW.calendar_object_id; END IF;
 ELSIF TG_TABLE_NAME='calendar_invites' THEN
  IF TG_OP<>'INSERT' THEN old_key:='invite:' || OLD.id; END IF;
  IF TG_OP<>'DELETE' THEN new_key:='invite:' || NEW.id; END IF;
 ELSIF TG_TABLE_NAME='calendars' THEN
  IF TG_OP<>'INSERT' THEN old_key:='calendar:' || OLD.id; END IF;
  IF TG_OP<>'DELETE' THEN new_key:='calendar:' || NEW.id; END IF;
 ELSIF TG_TABLE_NAME='users' THEN
  IF TG_OP<>'INSERT' THEN old_key:='user:' || OLD.id; END IF;
  IF TG_OP<>'DELETE' THEN new_key:='user:' || NEW.id; END IF;
 END IF;
 -- A stable order also covers object/attachment moves between calendars.
 FOR cal_id IN SELECT DISTINCT k FROM unnest(array_cat(COALESCE(graph_keys,ARRAY[]::TEXT[]),ARRAY[old_key,new_key])) AS keys(k) WHERE k IS NOT NULL ORDER BY k LOOP PERFORM tms_calendar_ping_touch(cal_id); END LOOP;
 RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER tms_ping_calendar_objects AFTER INSERT OR UPDATE OR DELETE ON calendar_objects FOR EACH ROW EXECUTE FUNCTION tms_calendar_ping_change();
CREATE TRIGGER tms_ping_calendar_attachments AFTER INSERT OR UPDATE OR DELETE ON calendar_attachments FOR EACH ROW EXECUTE FUNCTION tms_calendar_ping_change();
CREATE TRIGGER tms_ping_calendar_invites AFTER INSERT OR UPDATE OR DELETE ON calendar_invites FOR EACH ROW EXECUTE FUNCTION tms_calendar_ping_change();
CREATE TRIGGER tms_ping_calendar_acl AFTER INSERT OR UPDATE OR DELETE ON calendar_acl FOR EACH ROW EXECUTE FUNCTION tms_calendar_ping_change();
CREATE TRIGGER tms_ping_calendars_insert AFTER INSERT ON calendars FOR EACH ROW EXECUTE FUNCTION tms_calendar_ping_change();
CREATE TRIGGER tms_ping_calendars_delete AFTER DELETE ON calendars FOR EACH ROW EXECUTE FUNCTION tms_calendar_ping_change();
CREATE TRIGGER tms_ping_users_insert AFTER INSERT ON users FOR EACH ROW EXECUTE FUNCTION tms_calendar_ping_change();
CREATE TRIGGER tms_ping_users_delete AFTER DELETE ON users FOR EACH ROW EXECUTE FUNCTION tms_calendar_ping_change();
CREATE TRIGGER tms_ping_calendars_owner AFTER UPDATE OF user_id,id ON calendars FOR EACH ROW WHEN (OLD.user_id IS DISTINCT FROM NEW.user_id OR OLD.id IS DISTINCT FROM NEW.id) EXECUTE FUNCTION tms_calendar_ping_change();
CREATE TRIGGER tms_ping_users_identity AFTER UPDATE OF email,enabled,id ON users FOR EACH ROW WHEN (OLD.email IS DISTINCT FROM NEW.email OR OLD.enabled IS DISTINCT FROM NEW.enabled OR OLD.id IS DISTINCT FROM NEW.id) EXECUTE FUNCTION tms_calendar_ping_change();
CREATE TRIGGER tms_ping_truncate_calendar_objects AFTER TRUNCATE ON calendar_objects FOR EACH STATEMENT EXECUTE FUNCTION tms_calendar_ping_change();
CREATE TRIGGER tms_ping_truncate_calendar_attachments AFTER TRUNCATE ON calendar_attachments FOR EACH STATEMENT EXECUTE FUNCTION tms_calendar_ping_change();
CREATE TRIGGER tms_ping_truncate_calendar_invites AFTER TRUNCATE ON calendar_invites FOR EACH STATEMENT EXECUTE FUNCTION tms_calendar_ping_change();
CREATE TRIGGER tms_ping_truncate_calendar_acl AFTER TRUNCATE ON calendar_acl FOR EACH STATEMENT EXECUTE FUNCTION tms_calendar_ping_change();
CREATE TRIGGER tms_ping_truncate_calendars AFTER TRUNCATE ON calendars FOR EACH STATEMENT EXECUTE FUNCTION tms_calendar_ping_change();
CREATE TRIGGER tms_ping_truncate_users AFTER TRUNCATE ON users FOR EACH STATEMENT EXECUTE FUNCTION tms_calendar_ping_change();
-- Serialize before row/FK locks, using the existing calendar booking mutex.
-- +goose StatementBegin
CREATE FUNCTION tms_calendar_ping_serialize() RETURNS TRIGGER LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
 PERFORM pg_advisory_xact_lock(6071222815910778194);
 RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER tms_ping_serialize_calendar_objects BEFORE INSERT OR UPDATE OR DELETE ON calendar_objects FOR EACH STATEMENT EXECUTE FUNCTION tms_calendar_ping_serialize();
CREATE TRIGGER tms_ping_serialize_calendar_attachments BEFORE INSERT OR UPDATE OR DELETE ON calendar_attachments FOR EACH STATEMENT EXECUTE FUNCTION tms_calendar_ping_serialize();
CREATE TRIGGER tms_ping_serialize_calendar_invites BEFORE INSERT OR UPDATE OR DELETE ON calendar_invites FOR EACH STATEMENT EXECUTE FUNCTION tms_calendar_ping_serialize();
CREATE TRIGGER tms_ping_serialize_calendar_acl BEFORE INSERT OR UPDATE OR DELETE ON calendar_acl FOR EACH STATEMENT EXECUTE FUNCTION tms_calendar_ping_serialize();
CREATE TRIGGER tms_ping_serialize_calendars BEFORE INSERT OR UPDATE OR DELETE ON calendars FOR EACH STATEMENT EXECUTE FUNCTION tms_calendar_ping_serialize();
CREATE TRIGGER tms_ping_serialize_users_lifecycle BEFORE INSERT OR DELETE ON users FOR EACH STATEMENT EXECUTE FUNCTION tms_calendar_ping_serialize();
CREATE TRIGGER tms_ping_serialize_users_identity BEFORE UPDATE OF email,enabled,id ON users FOR EACH STATEMENT EXECUTE FUNCTION tms_calendar_ping_serialize();
CREATE TRIGGER tms_ping_serialize_domains BEFORE DELETE ON domains FOR EACH STATEMENT EXECUTE FUNCTION tms_calendar_ping_serialize();
CREATE TRIGGER tms_ping_serialize_tenants BEFORE DELETE ON tenants FOR EACH STATEMENT EXECUTE FUNCTION tms_calendar_ping_serialize();
-- Bind to the actual schema, not a caller's search_path or $user/temp schema.
-- +goose StatementBegin
DO $bind$
DECLARE schema_name TEXT:=current_schema();
BEGIN
 EXECUTE format('ALTER FUNCTION %I.tms_calendar_ping_touch(text) SET search_path TO pg_catalog,%I,pg_temp',schema_name,schema_name);
 EXECUTE format('ALTER FUNCTION %I.tms_calendar_ping_change() SET search_path TO pg_catalog,%I,pg_temp',schema_name,schema_name);
 EXECUTE format('ALTER FUNCTION %I.tms_calendar_ping_serialize() SET search_path TO pg_catalog,%I,pg_temp',schema_name,schema_name);
END;
$bind$;
-- +goose StatementEnd
-- +goose Down
DROP TRIGGER tms_ping_serialize_calendar_objects ON calendar_objects;
DROP TRIGGER tms_ping_serialize_calendar_attachments ON calendar_attachments;
DROP TRIGGER tms_ping_serialize_calendar_invites ON calendar_invites;
DROP TRIGGER tms_ping_serialize_calendar_acl ON calendar_acl;
DROP TRIGGER tms_ping_serialize_calendars ON calendars;
DROP TRIGGER tms_ping_serialize_users_lifecycle ON users;
DROP TRIGGER tms_ping_serialize_users_identity ON users;
DROP TRIGGER tms_ping_serialize_domains ON domains;
DROP TRIGGER tms_ping_serialize_tenants ON tenants;
DROP FUNCTION tms_calendar_ping_serialize();
DROP TRIGGER tms_ping_calendar_objects ON calendar_objects;
DROP TRIGGER tms_ping_calendar_attachments ON calendar_attachments;
DROP TRIGGER tms_ping_calendar_invites ON calendar_invites;
DROP TRIGGER tms_ping_calendar_acl ON calendar_acl;
DROP TRIGGER tms_ping_calendars_insert ON calendars;
DROP TRIGGER tms_ping_calendars_delete ON calendars;
DROP TRIGGER tms_ping_users_insert ON users;
DROP TRIGGER tms_ping_users_delete ON users;
DROP TRIGGER tms_ping_calendars_owner ON calendars;
DROP TRIGGER tms_ping_users_identity ON users;
DROP TRIGGER tms_ping_truncate_calendar_objects ON calendar_objects;
DROP TRIGGER tms_ping_truncate_calendar_attachments ON calendar_attachments;
DROP TRIGGER tms_ping_truncate_calendar_invites ON calendar_invites;
DROP TRIGGER tms_ping_truncate_calendar_acl ON calendar_acl;
DROP TRIGGER tms_ping_truncate_calendars ON calendars;
DROP TRIGGER tms_ping_truncate_users ON users;
DROP FUNCTION tms_calendar_ping_change();
DROP FUNCTION tms_calendar_ping_touch(TEXT);
DROP INDEX calendar_invites_object_ping;
DROP TABLE calendar_ping_revisions;
