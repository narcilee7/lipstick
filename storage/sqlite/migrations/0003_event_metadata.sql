-- +goose Up
-- Turn identity, step and causal object for the event model (ADR-0026).
ALTER TABLE events ADD COLUMN turn_id TEXT NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN step INTEGER NOT NULL DEFAULT 0;
ALTER TABLE events ADD COLUMN caused_by TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE events DROP COLUMN caused_by;
ALTER TABLE events DROP COLUMN step;
ALTER TABLE events DROP COLUMN turn_id;
