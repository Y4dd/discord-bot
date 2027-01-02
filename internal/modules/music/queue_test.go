package music

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"

	"github.com/Y4dd/jester/internal/app"
)

// testPlayer is playing the first letter of titles, with the others queued.
func testPlayer(t *testing.T, titles string) *Player {
	t.Helper()
	m := New(&app.App{})
	m.UseSilentAudio()
	p := newPlayer(m, 1, 2, 0, m.newConn(1))
	t.Cleanup(p.shutdown)
	var tracks []*Track
	for _, c := range titles {
		tracks = append(tracks, &Track{Title: string(c), Playable: string(c)})
	}
	if _, _, err := p.Enqueue(tracks, false); err != nil {
		t.Fatal(err)
	}
	waitPlaying(t, p, titles[:1])
	return p
}

func waitPlaying(t *testing.T, p *Player, title string) {
	t.Helper()
	for range 200 {
		if s := p.Snapshot(); s.Current != nil && s.Current.Title == title && !s.Loading {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%q never started: %s", title, state(p))
}

// state renders a session as "current|queue".
func state(p *Player) string {
	s := p.Snapshot()
	var b strings.Builder
	if s.Current != nil {
		b.WriteString(s.Current.Title)
	}
	b.WriteString("|")
	for _, t := range s.Queue {
		b.WriteString(t.Title)
	}
	return b.String()
}

func TestQueueEditing(t *testing.T) {
	cases := []struct {
		name  string
		start string
		do    func(p *Player) error
		want  string
		fails bool
	}{
		{"move up", "aBCDE", func(p *Player) error { _, _, err := p.Move(4, 1); return err }, "a|EBCD", false},
		{"move down", "aBCDE", func(p *Player) error { _, _, err := p.Move(1, 3); return err }, "a|CDBE", false},
		{"move past the end", "aBCDE", func(p *Player) error { _, _, err := p.Move(1, 99); return err }, "a|CDEB", false},
		{"move missing", "aBC", func(p *Player) error { _, _, err := p.Move(3, 1); return err }, "a|BC", true},
		{"remove range", "aBCDE", func(p *Player) error { _, err := p.RemoveRange(2, 3); return err }, "a|BE", false},
		{"remove range past the end", "aBCDE", func(p *Player) error { _, err := p.RemoveRange(3, 99); return err }, "a|BC", false},
		{"remove backwards range", "aBCDE", func(p *Player) error { _, err := p.RemoveRange(3, 2); return err }, "a|BCDE", true},
		{"clear", "aBCDE", func(p *Player) error { p.Clear(); return nil }, "a|", false},
		{"dedupe", "aBaCBC", func(p *Player) error { p.Dedupe(); return nil }, "a|BC", false},
		{"by ID, after the queue shifted", "aBCDE", func(p *Player) error {
			id := p.Snapshot().Queue[2].ID // D
			if _, err := p.RemoveRange(1, 1); err != nil {
				return err
			}
			_, err := p.RemoveID(id)
			return err
		}, "a|CE", false},
		{"by ID, already gone", "aBC", func(p *Player) error {
			id := p.Snapshot().Queue[0].ID
			p.Clear()
			_, err := p.RemoveID(id)
			return err
		}, "a|", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := testPlayer(t, c.start)
			if err := c.do(p); (err != nil) != c.fails {
				t.Errorf("err = %v", err)
			}
			if got := state(p); got != c.want {
				t.Errorf("state = %q, want %q", got, c.want)
			}
		})
	}
}

func TestJump(t *testing.T) {
	for _, c := range []struct {
		loop LoopMode
		want string
	}{{LoopOff, "D|E"}, {LoopTrack, "D|E"}, {LoopQueue, "D|EaBC"}} {
		p := testPlayer(t, "aBCDE")
		p.SetLoop(c.loop)
		p.SetPaused(true)
		if _, err := p.Jump(3); err != nil {
			t.Fatal(err)
		}
		waitPlaying(t, p, "D")
		if got := state(p); got != c.want {
			t.Errorf("loop %s: state = %q, want %q", c.loop, got, c.want)
		}
		if p.Snapshot().Paused {
			t.Error("still paused after jumping")
		}
		if _, err := p.Jump(9); err == nil {
			t.Error("jumping past the end should fail")
		}
	}
}

func TestQueueChoices(t *testing.T) {
	queue := []*Track{{Title: "Harder Better"}, {Title: "Around the World"}, {Title: strings.Repeat("x", 200)}}
	pick := func(typed string) (out []int) {
		for _, c := range queueChoices(queue, typed) {
			choice := c.(discord.AutocompleteChoiceInt)
			if len([]rune(choice.Name)) > 100 {
				t.Errorf("choice name too long for Discord: %d", len(choice.Name))
			}
			out = append(out, choice.Value)
		}
		return out
	}
	if got := pick(""); len(got) != 3 {
		t.Errorf("empty input: %v", got)
	}
	if got := pick("WORLD"); len(got) != 1 || got[0] != 2 {
		t.Errorf("by title: %v", got)
	}
	if got := pick("1"); len(got) != 1 || got[0] != 1 {
		t.Errorf("by number: %v", got)
	}
}

func TestAdvance(t *testing.T) {
	p := testPlayer(t, "abc")
	a := p.Snapshot().Current
	p.SetLoop(LoopQueue)
	p.advance(a, skipped)
	if got := state(p); got != "b|ca" {
		t.Fatalf("after a skip = %s", got)
	}
	p.advance(a, skipped)
	if got := state(p); got != "b|ca" {
		t.Errorf("a second advance past the same track skipped another one: %s", got)
	}
	p.advance(p.Snapshot().Current, failed)
	if got := state(p); got != "c|a" {
		t.Errorf("a broken track went back into the loop: %s", got)
	}
}

func TestStoppedPlayerStartsNoTimers(t *testing.T) {
	p := testPlayer(t, "a")
	p.shutdown()
	p.SetAlone(true)
	p.startIdleTimer()
	if p.aloneTimer != nil || p.idleTimer != nil {
		t.Error("a timer of a finished session would end the next one")
	}
}

// A list that is too long for the queue is added as far as it fits.
func TestQueueTakesWhatFits(t *testing.T) {
	p := testPlayer(t, "aB")
	many := make([]*Track, maxQueue)
	for i := range many {
		many[i] = &Track{Title: "x", Playable: "x"}
	}
	if n, pos, err := p.Enqueue(many, false); n != maxQueue-1 || pos != 2 || err != nil {
		t.Errorf("added %d at %d, %v; want %d at 2", n, pos, err, maxQueue-1)
	}
	if n := len(p.Snapshot().Queue); n != maxQueue {
		t.Errorf("queue holds %d, want %d", n, maxQueue)
	}
	if _, _, err := p.Enqueue(many[:1], true); err == nil {
		t.Error("a full queue took another song")
	}
	for left, want := range map[int]string{0: "1 track", 3: "1 track (3 didn't fit, the queue holds 500)"} {
		if got := (&PlayResult{Tracks: many[:1], Left: left}).Count(); got != want {
			t.Errorf("Count = %q, want %q", got, want)
		}
	}
}

// Changing the volume while a song is starting must not begin it where the song before it was.
func TestVolumeWhileStarting(t *testing.T) {
	p := testPlayer(t, "aB")
	p.mu.Lock()
	p.offset = 3 * time.Minute
	p.mu.Unlock()
	works, starting, release := p.m.openStream, make(chan struct{}), make(chan struct{})
	p.m.openStream = func(ctx context.Context, source string, seek time.Duration, volume int) (*audioStream, error) {
		if volume == 100 {
			close(starting)
			<-release
		}
		return works(ctx, source, seek, volume)
	}
	p.Skip()
	<-starting
	p.SetVolume(50)
	waitPlaying(t, p, "B")
	close(release)
	if pos := p.Snapshot().Position; pos >= time.Minute {
		t.Errorf("the next song began at %s", pos)
	}
}
