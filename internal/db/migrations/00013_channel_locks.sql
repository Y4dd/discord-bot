-- +goose Up
-- What @everyone could do in a channel before /lock, so /unlock can put it back.
CREATE TABLE channel_locks (
    channel_id INTEGER PRIMARY KEY,
    allow      INTEGER NOT NULL,
    deny       INTEGER NOT NULL
);

-- +goose Down
DROP TABLE channel_locks;
