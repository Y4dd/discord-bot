-- +goose Up
ALTER TABLE mod_cases ADD COLUMN expires_at INTEGER; -- NULL: a warning counts until it is revoked

-- +goose Down
ALTER TABLE mod_cases DROP COLUMN expires_at;
