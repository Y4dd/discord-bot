package music

import (
	"context"
	"testing"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
)

// leavingConn is a connection during which the only listener leaves.
type leavingConn struct {
	silentConn
	leave func()
}

func (c *leavingConn) Open(context.Context, snowflake.ID, bool, bool) error { c.leave(); return nil }

func TestLeavesWhenEveryoneLeftWhileConnecting(t *testing.T) {
	const guild, channel, user snowflake.ID = 1, 2, 3
	for _, leaves := range []bool{true, false} {
		caches := cache.New(cache.WithCaches(cache.FlagsAll))
		caches.SetSelfUser(discord.OAuth2User{User: discord.User{ID: 9}})
		ch := channel
		caches.AddVoiceState(discord.VoiceState{GuildID: guild, ChannelID: &ch, UserID: user})
		m := New(&app.App{Client: &bot.Client{Caches: caches}})
		m.UseSilentAudio()
		m.newConn = func(snowflake.ID) voice.Conn {
			return &leavingConn{silentConn{done: make(chan struct{})}, func() {
				if leaves {
					caches.RemoveVoiceState(guild, user)
				}
			}}
		}
		p, err := m.join(t.Context(), guild, channel, 0)
		if err != nil {
			t.Fatal(err)
		}
		p.mu.Lock()
		waiting := p.aloneTimer != nil
		p.mu.Unlock()
		if waiting != leaves {
			t.Errorf("listener leaves: %v, but waiting to leave: %v", leaves, waiting)
		}
		m.destroy(guild)
	}
}
