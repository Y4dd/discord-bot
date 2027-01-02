package app

import (
	"testing"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

func TestCheckGrantable(t *testing.T) {
	const guild, owner, low, mid, high snowflake.ID = 1, 2, 11, 12, 13
	c := &bot.Client{Caches: cache.New(cache.WithCaches(cache.FlagsAll))}
	c.Caches.AddGuild(discord.CacheGuild{Guild: discord.Guild{ID: guild, OwnerID: owner}})
	for id, pos := range map[snowflake.ID]int{low: 1, mid: 2, high: 3} {
		c.Caches.AddRole(discord.Role{ID: id, GuildID: guild, Position: pos})
	}
	admin := discord.Member{User: discord.User{ID: 3}, RoleIDs: []snowflake.ID{mid}}
	for role, ok := range map[snowflake.ID]bool{low: true, mid: false, high: false} {
		if err := CheckGrantable(c, guild, admin, role); (err == nil) != ok {
			t.Errorf("admin, role %d: %v", role, err)
		}
	}
	if err := CheckGrantable(c, guild, discord.Member{User: discord.User{ID: owner}}, high); err != nil {
		t.Errorf("owner: %v", err)
	}
}
