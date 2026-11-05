-- +goose Up
CREATE TABLE mod_cases (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    guild_id     INTEGER NOT NULL,
    case_no      INTEGER NOT NULL,
    action       TEXT    NOT NULL, -- warn | kick | ban | tempban | unban | timeout | untimeout | purge | lock | unlock
    target_id    INTEGER NOT NULL,
    moderator_id INTEGER NOT NULL,
    reason       TEXT    NOT NULL DEFAULT '',
    duration_s   INTEGER,          -- for tempban / timeout
    active       INTEGER NOT NULL DEFAULT 1, -- warnings can be revoked
    created_at   INTEGER NOT NULL,
    UNIQUE (guild_id, case_no)
);
CREATE INDEX mod_cases_target ON mod_cases (guild_id, target_id);

-- +goose Down
DROP TABLE mod_cases;
