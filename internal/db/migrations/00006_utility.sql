-- +goose Up
CREATE TABLE tags (
    guild_id   INTEGER NOT NULL,
    name       TEXT    NOT NULL,
    content    TEXT    NOT NULL,
    author_id  INTEGER NOT NULL,
    uses       INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (guild_id, name)
);

CREATE TABLE tickets (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    guild_id   INTEGER NOT NULL,
    thread_id  INTEGER NOT NULL UNIQUE,
    opener_id  INTEGER NOT NULL,
    status     TEXT    NOT NULL DEFAULT 'open', -- open | closed
    created_at INTEGER NOT NULL,
    closed_at  INTEGER
);
CREATE INDEX tickets_opener ON tickets (guild_id, opener_id, status);

CREATE TABLE birthdays (
    guild_id INTEGER NOT NULL,
    user_id  INTEGER NOT NULL,
    month    INTEGER NOT NULL,
    day      INTEGER NOT NULL,
    PRIMARY KEY (guild_id, user_id)
);
CREATE INDEX birthdays_date ON birthdays (month, day);

-- +goose Down
DROP TABLE birthdays;
DROP TABLE tickets;
DROP TABLE tags;
