package music

import (
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/discord-bot/internal/guildcfg"
)

func TestMusicAccess(t *testing.T) {
	const dj snowflake.ID = 42
	member := discord.PermissionSendMessages
	admin := discord.PermissionManageGuild
	cases := []struct {
		name  string
		cfg   guildcfg.Settings
		perms discord.Permissions
		roles []snowflake.ID
		ok    bool
	}{
		{"default: no DJ role set, regular member is blocked", guildcfg.Settings{}, member, nil, false},
		{"default: admin always allowed", guildcfg.Settings{}, admin, nil, true},
		{"DJ role set, member without it", guildcfg.Settings{DJRole: dj}, member, []snowflake.ID{7}, false},
		{"DJ role set, member with it", guildcfg.Settings{DJRole: dj}, member, []snowflake.ID{7, dj}, true},
		{"everyone mode ignores the role", guildcfg.Settings{DJRole: dj, MusicOpen: true}, member, nil, true},
	}
	for _, c := range cases {
		if err := musicAccess(c.cfg, c.perms, c.roles); (err == nil) != c.ok {
			t.Errorf("%s: err = %v", c.name, err)
		}
	}
}
