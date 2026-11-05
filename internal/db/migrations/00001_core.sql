-- +goose Up
CREATE TABLE guild_settings (
    guild_id INTEGER PRIMARY KEY,
    data     TEXT    NOT NULL DEFAULT '{}'
);

CREATE TABLE jobs (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    guild_id   INTEGER NOT NULL DEFAULT 0,
    type       TEXT    NOT NULL,
    -- optional dedupe/cancel key; at most one pending job per key
    key        TEXT,
    run_at     INTEGER NOT NULL, -- unix seconds
    payload    TEXT    NOT NULL DEFAULT '{}',
    attempts   INTEGER NOT NULL DEFAULT 0,
    status     TEXT    NOT NULL DEFAULT 'pending', -- pending | running | failed
    last_error TEXT
);
CREATE INDEX jobs_due ON jobs (status, run_at);
CREATE UNIQUE INDEX jobs_key ON jobs (key) WHERE key IS NOT NULL AND status != 'failed';

-- +goose Down
DROP TABLE jobs;
DROP TABLE guild_settings;
