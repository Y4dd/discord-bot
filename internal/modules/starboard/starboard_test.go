package starboard

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/guildcfg"
)

func TestShareable(t *testing.T) {
	const guild, verified, staff, muted snowflake.ID = 1, 2, 3, 4
	view := fmt.Sprint(int64(discord.PermissionViewChannel))
	rule := func(role snowflake.ID, allow bool) string {
		if allow {
			return fmt.Sprintf(`{"id":"%d","type":0,"allow":"%s","deny":"0"}`, role, view)
		}
		return fmt.Sprintf(`{"id":"%d","type":0,"allow":"0","deny":"%s"}`, role, view)
	}
	caches := cache.New(cache.WithCaches(cache.FlagsAll))
	for _, id := range []snowflake.ID{guild, verified, staff, muted} {
		r := discord.Role{ID: id, GuildID: guild}
		if id == guild {
			r.Permissions = discord.PermissionViewChannel
		}
		caches.AddRole(r)
	}
	channel := func(id snowflake.ID, typ int, extra string) snowflake.ID {
		var ch discord.UnmarshalChannel
		if err := json.Unmarshal(fmt.Appendf(nil, `{"id":"%d","type":%d,"guild_id":"1","name":"c"%s}`, id, typ, extra), &ch); err != nil {
			t.Fatal(err)
		}
		caches.AddChannel(ch.Channel.(discord.GuildChannel))
		return id
	}
	rules := func(r string) string { return `,"permission_overwrites":[` + r + `]` }

	open := channel(10, 0, "")
	private := channel(11, 0, rules(rule(guild, false)+","+rule(staff, true)))
	adult := channel(12, 0, `,"nsfw":true`)
	gated := channel(13, 0, rules(rule(guild, false)+","+rule(verified, true)))
	gatedBoard := channel(14, 0, rules(rule(guild, false)+","+rule(verified, true)))
	staffBoard := channel(15, 0, rules(rule(guild, false)+","+rule(staff, true)))
	thread := func(id snowflake.ID, typ int, parent snowflake.ID) snowflake.ID {
		return channel(id, typ, fmt.Sprintf(`,"parent_id":"%d","thread_metadata":{}`, parent))
	}
	for _, c := range []struct {
		name        string
		from, board snowflake.ID
		want        bool
	}{
		{"public channel", open, 20, true},
		{"staff channel", private, 20, false},
		{"age-restricted channel", adult, 20, false},
		{"age-restricted channel and starboard", adult, channel(21, 0, `,"nsfw":true`), true},
		{"server that hides everything until verified", gated, gatedBoard, true},
		{"staff channel on such a server", private, gatedBoard, false},
		{"staff channel to a staff starboard", private, staffBoard, true},
		{"public thread", thread(30, 11, open), 20, true},
		{"public thread in a staff channel", thread(31, 11, private), 20, false},
		{"thread in an age-restricted forum", thread(32, 11, channel(33, 15, `,"nsfw":true`)), 20, false},
		{"private thread", thread(34, 12, open), 20, false},
		{"unknown channel", 999, 20, false},
	} {
		channel(20, 0, "")
		if got := shareable(caches, c.from, c.board); got != c.want {
			t.Errorf("%s: shareable = %v", c.name, got)
		}
	}
}

// Reading the role cache inside a loop over it hangs the whole bot as soon as a role changes meanwhile.
func TestShareableWhileRolesChange(t *testing.T) {
	caches := cache.New(cache.WithCaches(cache.FlagsAll))
	for _, id := range []snowflake.ID{10, 20} {
		var ch discord.UnmarshalChannel
		if err := json.Unmarshal(fmt.Appendf(nil, `{"id":"%d","type":0,"guild_id":"1","name":"c"}`, id), &ch); err != nil {
			t.Fatal(err)
		}
		caches.AddChannel(ch.Channel.(discord.GuildChannel))
	}
	for id := range 50 {
		caches.AddRole(discord.Role{ID: snowflake.ID(id + 1), GuildID: 1, Permissions: discord.PermissionViewChannel})
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				for i := range 3000 {
					shareable(caches, 10, 20)
					caches.AddRole(discord.Role{ID: snowflake.ID(i%50 + 1), GuildID: 1})
				}
			})
		}
		wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("deadlock")
	}
}

func TestSpoilersStayHidden(t *testing.T) {
	image := func(name string, flags discord.AttachmentFlags) discord.Attachment {
		typ := "image/png"
		return discord.Attachment{Filename: name, URL: "https://x/" + name, ContentType: &typ, Flags: flags}
	}
	for _, hidden := range []discord.Attachment{image("SPOILER_a.png", 0), image("a.png", discord.AttachmentFlagIsSpoiler)} {
		e := starEmbed(&discord.Message{Attachments: []discord.Attachment{hidden}})
		if e.Image != nil || e.Footer == nil {
			t.Errorf("%s: image %v, footer %v", hidden.Filename, e.Image, e.Footer)
		}
		e = starEmbed(&discord.Message{Attachments: []discord.Attachment{hidden, image("b.png", 0)}})
		if e.Image == nil || e.Image.URL != "https://x/b.png" {
			t.Errorf("%s: the image that isn't a spoiler is missing", hidden.Filename)
		}
	}
}

// The same emoji is typed with or without an invisible U+FE0F, and Discord's reactions have their own preference.
func TestMatches(t *testing.T) {
	for _, c := range []struct {
		saved, reaction string
		want            bool
	}{
		{"", "⭐", true},
		{"⭐\ufe0f", "⭐", true},
		{"❤", "❤\ufe0f", true},
		{"⭐", "🌟", false},
	} {
		if got := matches(guildcfg.Settings{StarboardEmoji: c.saved}, 0, c.reaction); got != c.want {
			t.Errorf("saved %+q, reaction %+q: %v, want %v", c.saved, c.reaction, got, c.want)
		}
	}
	if matches(guildcfg.Settings{}, 5, "⭐") {
		t.Error("a server's own emoji named like the star counts")
	}
}
