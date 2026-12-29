package app

import (
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/omit"
)

// GuildOnly is the context list for commands that only make sense inside a server.
var GuildOnly = []discord.InteractionContextType{discord.InteractionContextTypeGuild}

// DMOnly is the context list for commands used in a direct message with the bot.
var DMOnly = []discord.InteractionContextType{discord.InteractionContextTypeBotDM}

// Perms returns a DefaultMemberPermissions value requiring the given permissions.
// Server admins can still override this in Server Settings → Integrations.
func Perms(p discord.Permissions) omit.Omit[*discord.Permissions] {
	return omit.New(&p)
}

// Ptr returns a pointer to v.
func Ptr[T any](v T) *T { return &v }
