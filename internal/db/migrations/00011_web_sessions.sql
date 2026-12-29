-- +goose Up
-- Dashboard logins. Only a hash of the cookie is stored, so a leaked backup can't be used to sign in.
CREATE TABLE web_sessions (
    token_hash TEXT    PRIMARY KEY,
    user_id    INTEGER NOT NULL,
    expires_at INTEGER NOT NULL -- unix seconds
);

-- +goose Down
DROP TABLE web_sessions;
