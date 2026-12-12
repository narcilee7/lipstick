-- +goose Up
-- The driver-encoded resumable handle, so a daemon can reopen the same
-- conversation after a restart instead of starting a fresh harness session.
ALTER TABLE sessions ADD COLUMN ref_driver TEXT NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN ref_value TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE sessions DROP COLUMN ref_value;
ALTER TABLE sessions DROP COLUMN ref_driver;
