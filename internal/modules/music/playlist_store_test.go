package music

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Y4dd/jester/internal/db"
)

func TestPlaylistStore(t *testing.T) {
	ctx := context.Background()
	conn, err := db.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	s := &PlaylistStore{db: conn}
	const user, other, guild = 100, 200, 900

	mine, err := s.Create(ctx, ScopeUser, user, "Chill", user)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, ScopeUser, user, "chill", user); err == nil {
		t.Fatal("duplicate names (case-insensitive) should be rejected")
	}
	if _, err := s.Create(ctx, ScopeUser, other, "Chill", other); err != nil {
		t.Fatalf("other users may reuse a name: %v", err)
	}
	server, err := s.Create(ctx, ScopeGuild, guild, "Chill", user)
	if err != nil {
		t.Fatal(err)
	}

	// ByName prefers the personal playlist, and never returns another user's.
	if p, _ := s.ByName(ctx, user, guild, "CHILL"); p == nil || p.ID != mine.ID {
		t.Fatalf("ByName = %+v, want personal", p)
	}
	if p, _ := s.ByName(ctx, 300, guild, "chill"); p == nil || p.ID != server.ID {
		t.Fatalf("ByName for a user without one = %+v, want server playlist", p)
	}
	if list, _ := s.Visible(ctx, user, guild); len(list) != 2 || list[0].Scope != ScopeUser {
		t.Fatalf("Visible = %+v", list)
	}

	tracks := []Track{
		{Title: "A", Playable: "a", Duration: time.Minute, Source: SourceYouTube},
		{Title: "B", Playable: "b", Source: SourceSoundCloud},
		{Title: "C", Playable: "c", Live: true, Source: SourceSpotify},
	}
	if n, err := s.Append(ctx, mine.ID, tracks, user); err != nil || n != 3 {
		t.Fatalf("Append = %d, %v", n, err)
	}
	if title, err := s.RemoveAt(ctx, mine.ID, 2); err != nil || title != "B" {
		t.Fatalf("RemoveAt = %q, %v", title, err)
	}
	got, _ := s.Tracks(ctx, mine.ID)
	if len(got) != 2 || got[0].Title != "A" || got[1].Title != "C" || got[0].Live || !got[1].Live || got[0].Duration != time.Minute {
		t.Fatalf("Tracks after remove = %+v", got)
	}
	// Positions stay contiguous: appending goes after C.
	_, _ = s.Append(ctx, mine.ID, []Track{{Title: "D", Playable: "d", Source: SourceYouTube}}, user)
	if _, err := s.RemoveAt(ctx, mine.ID, 3); err != nil {
		t.Fatalf("position 3 should be D: %v", err)
	}
	if _, err := s.RemoveAt(ctx, mine.ID, 9); err == nil {
		t.Fatal("removing a missing position should fail")
	}
	if ok, _ := s.Contains(ctx, mine.ID, "c"); !ok {
		t.Fatal("Contains(c) = false")
	}

	if err := s.Rename(ctx, server, "Party"); err != nil || server.Name != "Party" {
		t.Fatalf("Rename = %v", err)
	}
	liked, err := s.Liked(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := s.Liked(ctx, user); again.ID != liked.ID {
		t.Fatal("Liked should reuse the same playlist")
	}
	if err := s.Delete(ctx, mine.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Tracks(ctx, mine.ID); len(got) != 0 {
		t.Fatal("tracks should be deleted with the playlist")
	}
}

func TestPlaylistSizeLimit(t *testing.T) {
	ctx := context.Background()
	conn, err := db.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	s := &PlaylistStore{db: conn}
	p, _ := s.Create(ctx, ScopeUser, 1, "Big", 1)
	many := make([]Track, maxPlaylistLen+10)
	for i := range many {
		many[i] = Track{Title: "t", Playable: "p", Source: SourceYouTube}
	}
	if n, err := s.Append(ctx, p.ID, many, 1); err != nil || n != maxPlaylistLen {
		t.Fatalf("Append = %d, %v; want %d", n, err, maxPlaylistLen)
	}
	if _, err := s.Append(ctx, p.ID, many[:1], 1); err == nil {
		t.Fatal("full playlist should reject more tracks")
	}
}

func TestPlaylistMove(t *testing.T) {
	ctx := context.Background()
	conn, err := db.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	s := &PlaylistStore{db: conn}
	p, err := s.Create(ctx, ScopeUser, 1, "P", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(ctx, p.ID, []Track{{Title: "A"}, {Title: "B"}, {Title: "C"}, {Title: "D"}}, 1); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		from, to int
		want     string
	}{{1, 3, "BCAD"}, {4, 1, "DBCA"}, {2, 99, "DCAB"}, {2, 2, "DCAB"}} {
		tracks, _ := s.Tracks(ctx, p.ID)
		if err := s.Move(ctx, p.ID, tracks[c.from-1].ID, c.to); err != nil {
			t.Fatal(err)
		}
		tracks, _ = s.Tracks(ctx, p.ID)
		got := ""
		for i, tr := range tracks {
			got += tr.Title
			var pos int
			if err := conn.QueryRow(`SELECT position FROM playlist_tracks WHERE id = ?`, int64(tr.ID)).Scan(&pos); err != nil || pos != i+1 {
				t.Errorf("%s is at %d, want %d", tr.Title, pos, i+1)
			}
		}
		if got != c.want {
			t.Errorf("move %d→%d: %s, want %s", c.from, c.to, got, c.want)
		}
	}
	if err := s.Move(ctx, p.ID, 9999, 1); err == nil {
		t.Error("moving a missing track should fail")
	}

	// Several people change the playlist at once: each change hits the track that was meant.
	tracks, _ := s.Tracks(ctx, p.ID) // DCAB
	var wg sync.WaitGroup
	for _, tr := range tracks[:2] {
		wg.Go(func() {
			if title, err := s.Remove(ctx, p.ID, tr.ID); err != nil || title != tr.Title {
				t.Errorf("removed %q, %v; want %q", title, err, tr.Title)
			}
		})
	}
	wg.Go(func() {
		for range 20 {
			if err := s.Move(ctx, p.ID, tracks[3].ID, 1); err != nil {
				t.Error(err)
			}
		}
	})
	wg.Wait()
	if left, _ := s.Tracks(ctx, p.ID); len(left) != 2 || left[0].Title != "B" || left[1].Title != "A" {
		t.Errorf("left with %v, want B and A", left)
	}
	if _, err := s.Remove(ctx, p.ID, tracks[0].ID); err == nil {
		t.Error("removing a track twice should fail")
	}
}
