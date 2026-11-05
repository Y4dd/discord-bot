-- +goose Up
CREATE TABLE member_xp (
    guild_id   INTEGER NOT NULL,
    user_id    INTEGER NOT NULL,
    xp         INTEGER NOT NULL DEFAULT 0,
    messages   INTEGER NOT NULL DEFAULT 0,
    last_xp_at INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (guild_id, user_id)
);
CREATE INDEX member_xp_rank ON member_xp (guild_id, xp DESC);

CREATE TABLE starboard_posts (
    guild_id             INTEGER NOT NULL,
    source_channel_id    INTEGER NOT NULL,
    source_message_id    INTEGER PRIMARY KEY,
    starboard_message_id INTEGER NOT NULL,
    stars                INTEGER NOT NULL
);

CREATE TABLE giveaways (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    guild_id   INTEGER NOT NULL,
    channel_id INTEGER NOT NULL,
    message_id INTEGER NOT NULL DEFAULT 0,
    prize      TEXT    NOT NULL,
    winners    INTEGER NOT NULL,
    host_id    INTEGER NOT NULL,
    ends_at    INTEGER NOT NULL,
    status     TEXT    NOT NULL DEFAULT 'running', -- running | ended
    winner_ids TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX giveaways_guild ON giveaways (guild_id, status);

CREATE TABLE giveaway_entries (
    giveaway_id INTEGER NOT NULL REFERENCES giveaways (id) ON DELETE CASCADE,
    user_id     INTEGER NOT NULL,
    PRIMARY KEY (giveaway_id, user_id)
);

-- +goose Down
DROP TABLE giveaway_entries;
DROP TABLE giveaways;
DROP TABLE starboard_posts;
DROP TABLE member_xp;
