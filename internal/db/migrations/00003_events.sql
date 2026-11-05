-- +goose Up
CREATE TABLE event_series (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    guild_id            INTEGER NOT NULL,
    name                TEXT    NOT NULL,
    description         TEXT    NOT NULL DEFAULT '',
    channel_id          INTEGER NOT NULL DEFAULT 0, -- voice/stage channel; 0 = external event
    location            TEXT    NOT NULL DEFAULT '',
    duration_s          INTEGER NOT NULL,
    rrule               TEXT    NOT NULL DEFAULT '', -- empty = one-off
    tz                  TEXT    NOT NULL,
    dtstart             INTEGER NOT NULL,            -- first occurrence (unix)
    next_start          INTEGER NOT NULL,            -- current/upcoming occurrence (unix)
    discord_event_id    INTEGER NOT NULL DEFAULT 0,
    announce_channel_id INTEGER NOT NULL DEFAULT 0,
    ping_role_id        INTEGER NOT NULL DEFAULT 0,
    reminders           TEXT    NOT NULL DEFAULT '1440,15', -- minutes before start
    creator_id          INTEGER NOT NULL,
    status              TEXT    NOT NULL DEFAULT 'active', -- active | ended | cancelled
    created_at          INTEGER NOT NULL
);
CREATE INDEX event_series_guild ON event_series (guild_id, status);

CREATE TABLE event_rsvps (
    series_id  INTEGER NOT NULL REFERENCES event_series (id) ON DELETE CASCADE,
    occurrence INTEGER NOT NULL, -- occurrence start (unix)
    user_id    INTEGER NOT NULL,
    status     TEXT    NOT NULL, -- going | maybe | no
    PRIMARY KEY (series_id, occurrence, user_id)
);

-- +goose Down
DROP TABLE event_rsvps;
DROP TABLE event_series;
