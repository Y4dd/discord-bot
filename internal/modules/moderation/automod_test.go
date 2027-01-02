package moderation

import (
	"fmt"
	"testing"
	"time"

	"github.com/disgoorg/snowflake/v2"
)

func TestSpam(t *testing.T) {
	start := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	type post struct {
		after    time.Duration // the previous one
		text     string
		mentions int
	}
	times := func(n int, after time.Duration, text string) (out []post) {
		for i := range n {
			p := post{after: after, text: text}
			if text == "" {
				p.text = fmt.Sprint(i)
			}
			out = append(out, p)
		}
		return out
	}
	for name, tc := range map[string]struct {
		posts   []post
		removed int
	}{
		"fast chatter":                       {times(7, time.Second, ""), 0},
		"a flood":                            {times(8, time.Second, ""), 8},
		"a flood that goes on":               {times(20, time.Second, ""), 20},
		"steady talk":                        {times(40, 1500*time.Millisecond, ""), 0},
		"the same thing three times":         {times(3, time.Second, "lol"), 0},
		"the same thing four times":          {times(4, 9*time.Second, "lol"), 4},
		"the same thing now and then":        {times(20, 11*time.Second, "lol"), 0},
		"pictures without text":              {append(append(times(1, 9*time.Second, "hi"), make([]post, 5)...), times(1, 0, "x")...), 0},
		"a repeated message amid other talk": {append(times(3, time.Second, "buy"), post{time.Second, "hi", 0}, post{time.Second, "buy", 0}), 4},
		"nine mentions":                      {[]post{{0, "team", 9}}, 0},
		"ten mentions":                       {[]post{{0, "hello", 0}, {0, "raid", 10}}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			var w watch
			now, removed := start, map[snowflake.ID]bool{}
			for i, p := range tc.posts {
				now = now.Add(p.after)
				id := snowflake.New(now) + snowflake.ID(i)
				w.spam(1, 3, said{id: id + 1000, text: p.text}, 0) // what others say doesn't count
				_, remove := w.spam(1, 2, said{id: id, text: p.text}, p.mentions)
				for _, s := range remove {
					if removed[s.id] {
						t.Error("a message was removed twice")
					}
					removed[s.id] = true
				}
			}
			if len(removed) != tc.removed {
				t.Errorf("removed %d messages, want %d", len(removed), tc.removed)
			}
		})
	}
}

func TestWatchForgets(t *testing.T) {
	var w watch
	start := time.Now()
	for i := range 50 {
		w.spam(1, snowflake.ID(i+1), said{id: snowflake.New(start)}, 0)
	}
	w.spam(1, 99, said{id: snowflake.New(start.Add(2 * time.Minute))}, 0)
	if len(w.chatters) != 1 {
		t.Errorf("%d people are still remembered", len(w.chatters))
	}
	if !w.mayWarn(1, 99) || w.mayWarn(1, 99) {
		t.Error("want one warning per burst")
	}
}
