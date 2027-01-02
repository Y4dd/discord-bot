-- +goose Up
-- The local date (YYYY-MM-DD) each member was last congratulated. Replaces one date per server, which left out
-- members who added their birthday later that day.
CREATE TABLE birthday_greetings (
    guild_id INTEGER NOT NULL,
    user_id  INTEGER NOT NULL,
    date     TEXT    NOT NULL,
    PRIMARY KEY (guild_id, user_id)
);
INSERT INTO birthday_greetings SELECT b.guild_id, b.user_id, r.date FROM birthdays b JOIN birthday_runs r ON r.guild_id = b.guild_id;
DROP TABLE birthday_runs;

-- +goose Down
CREATE TABLE birthday_runs (
    guild_id INTEGER PRIMARY KEY,
    date     TEXT    NOT NULL
);
INSERT INTO birthday_runs SELECT guild_id, MAX(date) FROM birthday_greetings GROUP BY guild_id;
DROP TABLE birthday_greetings;
