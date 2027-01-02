-- +goose Up
-- When the repeat rule puts the current occurrence. next_start differs from it if someone moved that occurrence.
ALTER TABLE event_series ADD COLUMN slot INTEGER NOT NULL DEFAULT 0;
UPDATE event_series SET slot = next_start;

-- +goose Down
ALTER TABLE event_series DROP COLUMN slot;
