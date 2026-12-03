-- +goose Up
CREATE INDEX calendar_deliveries_recipient_due ON calendar_deliveries(recipient_user_id,state,next_attempt,lease_until);
CREATE INDEX travel_jobs_user_due ON travel_jobs(user_id,state,next_attempt,lease_until);
-- +goose Down
DROP INDEX travel_jobs_user_due;
DROP INDEX calendar_deliveries_recipient_due;
