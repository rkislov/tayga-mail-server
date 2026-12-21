-- +goose Up
-- Keep the organizer FK and identity of local meetings intact. A cancellation
-- may arrive before the first REQUEST or outlive a removed calendar object.
CREATE TABLE external_calendar_invites (
    id TEXT PRIMARY KEY,
    attendee_user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    attendee_email TEXT NOT NULL,
    organizer_email TEXT NOT NULL,
    event_uid TEXT NOT NULL,
    calendar_object_id TEXT UNIQUE REFERENCES calendar_objects(id) ON DELETE SET NULL,
    summary TEXT NOT NULL,
    partstat TEXT NOT NULL,
    proposed_start TIMESTAMP,
    proposed_end TIMESTAMP,
    event_sequence INTEGER NOT NULL,
    event_stamp BIGINT NOT NULL,
    cancelled BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMP NOT NULL,
    updated_at TIMESTAMP NOT NULL,
    UNIQUE (attendee_user_id, organizer_email, event_uid)
);
CREATE INDEX external_invites_uid ON external_calendar_invites(event_uid);
CREATE VIEW calendar_received_invites AS
 SELECT id, organizer_user_id, attendee_email, attendee_user_id, event_uid, calendar_object_id,
        summary, partstat, proposed_start, proposed_end, created_at, updated_at
 FROM calendar_invites
 UNION ALL
 SELECT id, '', attendee_email, attendee_user_id, event_uid, calendar_object_id,
        summary, partstat, proposed_start, proposed_end, created_at, updated_at
 FROM external_calendar_invites WHERE calendar_object_id IS NOT NULL;
-- +goose Down
DROP VIEW calendar_received_invites;
DROP TABLE external_calendar_invites;
