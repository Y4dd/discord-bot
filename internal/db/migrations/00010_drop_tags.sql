-- +goose Up
-- The tags feature was removed.
DROP TABLE IF EXISTS tags;

-- +goose Down
CREATE TABLE tags (
    guild_id   INTEGER NOT NULL,
    name       TEXT    NOT NULL,
    content    TEXT    NOT NULL,
    author_id  INTEGER NOT NULL,
    uses       INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (guild_id, name)
);
