package moderation

import (
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/amjadw/discord-bot/internal/app"
)

// checkHierarchy verifies both the moderator and the bot outrank the target.
// target may be nil when the user isn't a member (e.g. banning by ID), in which case only self-checks apply.
func checkHierarchy(c *bot.Client, guildID snowflake.ID, moderator discord.Member, target *discord.Member) error {
	if target == nil {
		return nil
	}
	if target.User.ID == moderator.User.ID {
		return app.Errorf("You can't moderate yourself.")
	}
	if target.User.ID == c.ID() {
		return app.Errorf("I can't moderate myself.")
	}
	guild, ok := c.Caches.Guild(guildID)
	if ok && target.User.ID == guild.OwnerID {
		return app.Errorf("The server owner can't be moderated.")
	}
	targetPos := app.HighestRolePosition(c, guildID, target.RoleIDs)
	if !ok || moderator.User.ID != guild.OwnerID {
		if app.HighestRolePosition(c, guildID, moderator.RoleIDs) <= targetPos {
			return app.Errorf("You can't moderate %s: their highest role is equal to or above yours.", target.User.Mention())
		}
	}
	if self, ok := c.Caches.SelfMember(guildID); ok {
		if app.HighestRolePosition(c, guildID, self.RoleIDs) <= targetPos {
			return app.Errorf("I can't moderate %s: their highest role is equal to or above mine. Move my role higher.", target.User.Mention())
		}
	}
	return nil
}
