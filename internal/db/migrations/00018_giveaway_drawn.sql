-- +goose Up
-- Who has won once isn't drawn again by a reroll, also after being replaced.
ALTER TABLE giveaway_entries ADD COLUMN drawn INTEGER NOT NULL DEFAULT 0;
UPDATE giveaway_entries SET drawn = 1 WHERE EXISTS (
    SELECT 1 FROM giveaways g WHERE g.id = giveaway_id AND ',' || g.winner_ids || ',' LIKE '%,' || user_id || ',%');

-- +goose Down
ALTER TABLE giveaway_entries DROP COLUMN drawn;
