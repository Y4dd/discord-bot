-- +goose Up
-- Per-user preferences that apply across all servers.
CREATE TABLE user_settings (
    user_id  INTEGER PRIMARY KEY,
    timezone TEXT    NOT NULL DEFAULT ''
);

-- +goose Down
DROP TABLE user_settings;
