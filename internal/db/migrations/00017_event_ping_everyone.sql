-- +goose Up
-- @everyone as an event's ping role used to ping nobody. Now that it works, events made before must not suddenly use it.
UPDATE event_series SET ping_role_id = 0 WHERE ping_role_id = guild_id;

-- +goose Down
SELECT 1;
