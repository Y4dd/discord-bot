package music

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Y4dd/jester/internal/app"
)

// The next song is loaded before the current one ends, and again if something changes in the meantime.
func TestNextSongIsReady(t *testing.T) {
	const length = 30 * time.Second
	for _, c := range []struct {
		name    string
		do      func(p *Player) // once the next song is ready
		loaded  string          // titles and volumes, with ! for those that had to play at once
		next    string          // what plays after the current song
		dropped int             // songs that were loaded and never played
	}{
		{"nothing changes", func(*Player) {}, "A100! B100", "B", 0},
		{"another song is moved up", func(p *Player) { _, _, _ = p.Move(2, 1) }, "A100! B100 C100", "C", 1},
		{"volume", func(p *Player) { p.SetVolume(50) }, "A100! B100 A50! B50", "B", 1},
		{"queue cleared", func(p *Player) { p.Clear() }, "A100! B100", "", 1},
		{"song loops", func(p *Player) { p.SetLoop(LoopTrack) }, "A100! B100 A100", "A", 1},
		{"seek in a loop", func(p *Player) {
			p.SetLoop(LoopTrack)
			for tries, again := 0, false; !again && tries < 2000; tries++ { // until A is ready to start over
				time.Sleep(time.Millisecond)
				_, _ = p.ProvideOpusFrame()
				p.mu.Lock()
				again = p.ready.track.Title == "A" && p.ready.stream != nil
				p.mu.Unlock()
			}
			_ = p.Seek(15 * time.Second)
		}, "A100! B100 A100 A100! A100", "A", 2},
		{"skip", func(p *Player) { p.Skip() }, "A100! B100", "B", 0},
		{"long pause", func(p *Player) {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.ready.at = p.ready.at.Add(-time.Hour)
		}, "A100! B100 B100!", "B", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := New(&app.App{})
			m.UseSilentAudio()
			var mu sync.Mutex
			var loaded []string
			dropped := 0
			var p *Player
			m.openStream = func(_ context.Context, source string, _ time.Duration, volume int) (*audioStream, error) {
				song := fmt.Sprint(source, volume)
				if p.Snapshot().Loading {
					song += "!"
				}
				mu.Lock()
				defer mu.Unlock()
				loaded = append(loaded, song)
				s := &audioStream{frames: make(chan []byte, length/frameLength)}
				for range cap(s.frames) {
					s.frames <- nil
				}
				close(s.frames)
				s.cancel = func() {
					mu.Lock()
					defer mu.Unlock()
					if len(s.frames) == cap(s.frames) {
						dropped++
					}
				}
				return s, nil
			}
			p = newPlayer(m, 1, 2, 0, m.newConn(1))
			defer p.shutdown()
			if _, _, err := p.Enqueue([]*Track{{Title: "A", Playable: "A", Duration: length}, {Title: "B", Playable: "B", Duration: length},
				{Title: "C", Playable: "C", Duration: length}}, false); err != nil {
				t.Fatal(err)
			}
			playUntil := func(what string, done func(s Snapshot) bool) {
				t.Helper()
				for deadline := time.Now().Add(5 * time.Second); !done(p.Snapshot()); time.Sleep(50 * time.Microsecond) {
					for range 5 {
						_, _ = p.ProvideOpusFrame()
					}
					if time.Now().After(deadline) {
						t.Fatalf("%s: never happened, at %s", what, state(p))
					}
				}
			}
			playUntil("the next song is ready", func(Snapshot) bool {
				p.mu.Lock()
				defer p.mu.Unlock()
				return p.ready != nil && p.ready.stream != nil
			})
			if pos := p.Snapshot().Position; pos < length-loadAhead {
				t.Errorf("loaded the next song at %s already", pos)
			}
			c.do(p)
			playUntil("the next song plays", func(s Snapshot) bool {
				if s.Current == nil {
					return c.next == ""
				}
				return s.Current.Title == c.next && !s.Loading && s.Position > 0 && s.Position < length-loadAhead
			})
			mu.Lock()
			defer mu.Unlock()
			if got := strings.Join(loaded, " "); got != c.loaded || dropped != c.dropped {
				t.Errorf("loaded %q and dropped %d, want %q and %d", got, dropped, c.loaded, c.dropped)
			}
		})
	}
}
