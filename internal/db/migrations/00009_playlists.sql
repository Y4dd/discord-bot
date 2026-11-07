-- +goose Up
CREATE TABLE playlists (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    scope      TEXT    NOT NULL, -- user | guild
    owner_id   INTEGER NOT NULL, -- user ID or guild ID, depending on scope
    name       TEXT    NOT NULL,
    created_by INTEGER NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX playlists_name ON playlists (scope, owner_id, name COLLATE NOCASE);

CREATE TABLE playlist_tracks (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    playlist_id INTEGER NOT NULL REFERENCES playlists (id) ON DELETE CASCADE,
    position    INTEGER NOT NULL, -- 1-based, contiguous
    title       TEXT    NOT NULL,
    url         TEXT    NOT NULL DEFAULT '',
    playable    TEXT    NOT NULL,
    duration_s  INTEGER NOT NULL DEFAULT 0,
    source      TEXT    NOT NULL,
    added_by    INTEGER NOT NULL,
    added_at    INTEGER NOT NULL
);
CREATE INDEX playlist_tracks_order ON playlist_tracks (playlist_id, position);

-- +goose Down
DROP TABLE playlist_tracks;
DROP TABLE playlists;
