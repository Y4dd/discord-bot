-- +goose Up
-- Last local date (YYYY-MM-DD) birthdays were announced per guild, so each day runs once.
CREATE TABLE birthday_runs (
    guild_id INTEGER PRIMARY KEY,
    date     TEXT    NOT NULL
);

-- +goose Down
DROP TABLE birthday_runs;
