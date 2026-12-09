CREATE TABLE mail_send_schedules (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    sender TEXT NOT NULL,
    sender_user_id TEXT NOT NULL,
    sender_mode TEXT NOT NULL,
    subject TEXT NOT NULL,
    message_id TEXT NOT NULL,
    data BYTEA NOT NULL,
    send_at BIGINT NOT NULL,
    UNIQUE (user_id, message_id)
);
ALTER TABLE calendar_deliveries ADD COLUMN mail_schedule_id TEXT REFERENCES mail_send_schedules(id) ON DELETE CASCADE;
CREATE INDEX calendar_deliveries_mail_schedule ON calendar_deliveries(mail_schedule_id,state);
CREATE INDEX mail_send_schedules_user ON mail_send_schedules(user_id,send_at);

CREATE TABLE mail_snoozes (
    message_id TEXT PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    mailbox_id TEXT NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
    uid BIGINT NOT NULL,
    wake_at BIGINT NOT NULL
);
CREATE INDEX mail_snoozes_due ON mail_snoozes(wake_at,message_id);
CREATE INDEX mail_snoozes_user ON mail_snoozes(user_id,wake_at);
