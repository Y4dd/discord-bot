package music

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Y4dd/jester/internal/app"
)

// When nothing will play, the rest of the queue is kept instead of failing song by song.
func TestStopsAfterManyFailures(t *testing.T) {
	m := New(&app.App{})
	m.UseSilentAudio()
	works := m.openStream
	var mu sync.Mutex
	var tried []string
	m.openStream = func(ctx context.Context, source string, seek time.Duration, volume int) (*audioStream, error) {
		mu.Lock()
		defer mu.Unlock()
		tried = append(tried, source)
		if source == "good" {
			return works(ctx, source, seek, volume)
		}
		return nil, errors.New("blocked")
	}
	p := newPlayer(m, 1, 2, 0, m.newConn(1))
	defer p.shutdown()
	tries := func(want int) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			mu.Lock()
			n := len(tried)
			mu.Unlock()
			if s := p.Snapshot(); n >= want && (s.Current == nil || tried[n-1] == "good") && !s.Loading {
				break
			}
		}
		time.Sleep(20 * time.Millisecond) // for one try too many
		mu.Lock()
		defer mu.Unlock()
		if len(tried) != want {
			t.Fatalf("tried %d songs, want %d", len(tried), want)
		}
	}
	add := func(wantPos int, sources ...string) {
		t.Helper()
		var tracks []*Track
		for _, s := range sources {
			tracks = append(tracks, &Track{Title: s, Playable: s})
		}
		if _, pos, err := p.Enqueue(tracks, false); err != nil || pos != wantPos {
			t.Fatalf("position %d, %v; want %d", pos, err, wantPos)
		}
	}

	add(0, "bad", "bad", "bad", "bad", "bad", "bad", "bad")
	tries(maxFails)
	if n := len(p.Snapshot().Queue); n != 2 {
		t.Fatalf("%d songs left in the queue, want 2", n)
	}
	add(3, "good") // tries again, starting with the two that were left
	tries(maxFails + 3)
	if s := p.Snapshot(); s.Current == nil || s.Current.Title != "good" {
		t.Fatal("the song that works isn't playing")
	}
}
