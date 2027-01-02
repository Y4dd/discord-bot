-- +goose Up
-- Everyone who joined up to this time (Unix seconds) was handled. Who joined later did so while the bot was offline.
CREATE TABLE joins_handled (
    guild_id INTEGER PRIMARY KEY,
    until    INTEGER NOT NULL
);

-- +goose Down
DROP TABLE joins_handled;
