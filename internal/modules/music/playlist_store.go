package music

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
)

const (
	ScopeUser  = "user"
	ScopeGuild = "guild"

	maxPlaylistLen     = 500
	maxUserPlaylists   = 25
	maxGuildPlaylists  = 50
	maxPlaylistNameLen = 50
	likedPlaylistName  = "Liked songs"
)

type Playlist struct {
	ID        int64
	Scope     string
	OwnerID   snowflake.ID
	Name      string
	CreatedBy snowflake.ID
	Tracks    int
}

// Label is how the playlist is shown in lists and autocomplete.
func (p Playlist) Label() string {
	if p.Scope == ScopeGuild {
		return "🏠 " + p.Name
	}
	return "👤 " + p.Name
}

type PlaylistStore struct{ db *sql.DB }

const playlistSelect = `SELECT p.id, p.scope, p.owner_id, p.name, p.created_by,
	(SELECT COUNT(*) FROM playlist_tracks t WHERE t.playlist_id = p.id) FROM playlists p`

func scanPlaylists(rows *sql.Rows) ([]Playlist, error) {
	defer rows.Close()
	var out []Playlist
	for rows.Next() {
		var p Playlist
		var owner, creator int64
		if err := rows.Scan(&p.ID, &p.Scope, &owner, &p.Name, &creator, &p.Tracks); err != nil {
			return nil, err
		}
		p.OwnerID, p.CreatedBy = snowflake.ID(owner), snowflake.ID(creator)
		out = append(out, p)
	}
	return out, rows.Err()
}

func validName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > maxPlaylistNameLen {
		return "", app.Errorf("Playlist names must be 1-%d characters.", maxPlaylistNameLen)
	}
	return name, nil
}

func (s *PlaylistStore) Create(ctx context.Context, scope string, owner snowflake.ID, name string, createdBy snowflake.ID) (*Playlist, error) {
	name, err := validName(name)
	if err != nil {
		return nil, err
	}
	limit := maxUserPlaylists
	if scope == ScopeGuild {
		limit = maxGuildPlaylists
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM playlists WHERE scope = ? AND owner_id = ?`, scope, int64(owner)).Scan(&n); err != nil {
		return nil, err
	}
	if n >= limit {
		return nil, app.Errorf("You've reached the limit of %d playlists here. Delete one first.", limit)
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO playlists (scope, owner_id, name, created_by, created_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		scope, int64(owner), name, int64(createdBy), time.Now().Unix())
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, app.Errorf("A playlist called **%s** already exists there.", name)
	}
	id, _ := res.LastInsertId()
	return &Playlist{ID: id, Scope: scope, OwnerID: owner, Name: name, CreatedBy: createdBy}, nil
}

func (s *PlaylistStore) Get(ctx context.Context, id int64) (*Playlist, error) {
	rows, err := s.db.QueryContext(ctx, playlistSelect+` WHERE p.id = ?`, id)
	if err != nil {
		return nil, err
	}
	list, err := scanPlaylists(rows)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

// ByName finds a playlist visible to the user by name: their own first, then the server's.
func (s *PlaylistStore) ByName(ctx context.Context, userID, guildID snowflake.ID, name string) (*Playlist, error) {
	rows, err := s.db.QueryContext(ctx, playlistSelect+`
		WHERE p.name = ? COLLATE NOCASE AND ((p.scope = 'user' AND p.owner_id = ?) OR (p.scope = 'guild' AND p.owner_id = ?))
		ORDER BY p.scope = 'guild' LIMIT 1`, strings.TrimSpace(name), int64(userID), int64(guildID))
	if err != nil {
		return nil, err
	}
	list, err := scanPlaylists(rows)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

// Visible lists the user's personal playlists followed by the server's.
func (s *PlaylistStore) Visible(ctx context.Context, userID, guildID snowflake.ID) ([]Playlist, error) {
	rows, err := s.db.QueryContext(ctx, playlistSelect+`
		WHERE (p.scope = 'user' AND p.owner_id = ?) OR (p.scope = 'guild' AND p.owner_id = ?)
		ORDER BY p.scope = 'guild', p.name COLLATE NOCASE`, int64(userID), int64(guildID))
	if err != nil {
		return nil, err
	}
	return scanPlaylists(rows)
}

func (s *PlaylistStore) Tracks(ctx context.Context, id int64) ([]Track, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, title, url, playable, duration_s, source, added_by, live FROM playlist_tracks WHERE playlist_id = ? ORDER BY position`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Track
	for rows.Next() {
		var t Track
		var dur, by int64
		var src string
		if err := rows.Scan(&t.ID, &t.Title, &t.URL, &t.Playable, &dur, &src, &by, &t.Live); err != nil {
			return nil, err
		}
		t.Duration, t.Source, t.Requester = time.Duration(dur)*time.Second, Source(src), snowflake.ID(by)
		out = append(out, t)
	}
	return out, rows.Err()
}

// Append adds tracks to the end, up to the playlist size limit. Returns how many were added.
func (s *PlaylistStore) Append(ctx context.Context, id int64, tracks []Track, addedBy snowflake.ID) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM playlist_tracks WHERE playlist_id = ?`, id).Scan(&count); err != nil {
		return 0, err
	}
	room := maxPlaylistLen - count
	if room <= 0 {
		return 0, app.Errorf("That playlist is full (%d tracks).", maxPlaylistLen)
	}
	if len(tracks) > room {
		tracks = tracks[:room]
	}
	now := time.Now().Unix()
	for i, t := range tracks {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO playlist_tracks (playlist_id, position, title, url, playable, duration_s, source, added_by, added_at, live)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, count+i+1, t.Title, t.URL, t.Playable, int64(t.Duration.Seconds()), string(t.Source), int64(addedBy), now, t.Live); err != nil {
			return 0, err
		}
	}
	return len(tracks), tx.Commit()
}

// RemoveAt deletes the track at 1-based position pos and closes the gap.
func (s *PlaylistStore) RemoveAt(ctx context.Context, id int64, pos int) (string, error) {
	return s.remove(ctx, id, "position", int64(pos), app.Errorf("There's no track at position %d.", pos))
}

// Remove deletes a track by its row ID and closes the gap.
func (s *PlaylistStore) Remove(ctx context.Context, id int64, trackID uint64) (string, error) {
	return s.remove(ctx, id, "id", int64(trackID), errTrackGone)
}

var errTrackGone = app.Errorf("That track is no longer in the playlist.")

func (s *PlaylistStore) remove(ctx context.Context, id int64, column string, value int64, missing error) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var title string
	var pos int
	err = tx.QueryRowContext(ctx, `SELECT title, position FROM playlist_tracks WHERE playlist_id = ? AND `+column+` = ?`, id, value).Scan(&title, &pos)
	if errors.Is(err, sql.ErrNoRows) {
		return "", missing
	}
	if err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM playlist_tracks WHERE playlist_id = ? AND position = ?`, id, pos); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE playlist_tracks SET position = position - 1 WHERE playlist_id = ? AND position > ?`, id, pos); err != nil {
		return "", err
	}
	return title, tx.Commit()
}

// Move puts a track at 1-based position to, shifting the ones in between. Past the end means last.
func (s *PlaylistStore) Move(ctx context.Context, id int64, trackID uint64, to int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var from, count int
	err = tx.QueryRowContext(ctx, `SELECT position, (SELECT COUNT(*) FROM playlist_tracks WHERE playlist_id = ?1) FROM playlist_tracks WHERE playlist_id = ?1 AND id = ?2`,
		id, int64(trackID)).Scan(&from, &count)
	if errors.Is(err, sql.ErrNoRows) {
		return errTrackGone
	}
	if err != nil {
		return err
	}
	to = min(max(to, 1), count)
	if _, err := tx.ExecContext(ctx, `UPDATE playlist_tracks SET position = CASE
			WHEN position = ?1 THEN ?2
			WHEN ?1 < ?2 THEN position - 1
			ELSE position + 1 END
		WHERE playlist_id = ?3 AND position BETWEEN MIN(?1, ?2) AND MAX(?1, ?2)`, from, to, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *PlaylistStore) Rename(ctx context.Context, p *Playlist, name string) error {
	name, err := validName(name)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE OR IGNORE playlists SET name = ? WHERE id = ?`, name, p.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return app.Errorf("A playlist called **%s** already exists there.", name)
	}
	p.Name = name
	return nil
}

func (s *PlaylistStore) Delete(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM playlists WHERE id = ?`, id)
	return err
}

// Liked returns the user's personal "Liked songs" playlist, creating it if needed.
func (s *PlaylistStore) Liked(ctx context.Context, userID snowflake.ID) (*Playlist, error) {
	rows, err := s.db.QueryContext(ctx, playlistSelect+` WHERE p.scope = 'user' AND p.owner_id = ? AND p.name = ? COLLATE NOCASE`,
		int64(userID), likedPlaylistName)
	if err != nil {
		return nil, err
	}
	list, err := scanPlaylists(rows)
	if err != nil {
		return nil, err
	}
	if len(list) > 0 {
		return &list[0], nil
	}
	return s.Create(ctx, ScopeUser, userID, likedPlaylistName, userID)
}

// Contains reports whether the playlist already has a track with this playable source.
func (s *PlaylistStore) Contains(ctx context.Context, id int64, playable string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM playlist_tracks WHERE playlist_id = ? AND playable = ?`, id, playable).Scan(&n)
	return n > 0, err
}
