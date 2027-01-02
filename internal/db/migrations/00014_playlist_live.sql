-- +goose Up
-- Live streams can't be resumed at a position, so a saved one has to be known as live when it plays again.
ALTER TABLE playlist_tracks ADD COLUMN live INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE playlist_tracks DROP COLUMN live;
