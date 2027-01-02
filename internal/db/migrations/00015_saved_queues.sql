-- +goose Up
-- The queue of a music session the bot had to end, for the button that brings it back.
CREATE TABLE saved_queues (
    guild_id INTEGER PRIMARY KEY,
    tracks   TEXT NOT NULL -- JSON
);

-- +goose Down
DROP TABLE saved_queues;
