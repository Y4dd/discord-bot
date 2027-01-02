package app

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

// HighestRolePosition returns the position of the highest of roleIDs (0 = @everyone only).
func HighestRolePosition(c *bot.Client, guildID snowflake.ID, roleIDs []snowflake.ID) int {
	best := 0
	for _, id := range roleIDs {
		if r, ok := c.Caches.Role(guildID, id); ok && r.Position > best {
			best = r.Position
		}
	}
	return best
}

// CheckAssignable verifies the bot can grant roleID (exists, not managed/@everyone, below the bot's top role).
func CheckAssignable(c *bot.Client, guildID, roleID snowflake.ID) error {
	role, ok := c.Caches.Role(guildID, roleID)
	if !ok {
		return Errorf("That role no longer exists.")
	}
	if role.ID == guildID || role.Managed {
		return Errorf("%s is managed by Discord or an integration and can't be assigned.", discord.RoleMention(role.ID))
	}
	if self, ok := c.Caches.SelfMember(guildID); ok {
		if HighestRolePosition(c, guildID, self.RoleIDs) <= role.Position {
			return Errorf("%s is above my highest role, so I can't assign it. Move my role higher in Server Settings → Roles.", discord.RoleMention(role.ID))
		}
	}
	return nil
}

// CheckGrantable is CheckAssignable for a role that member wants the bot to hand out. Members can only
// pick roles below their own highest one, or they could use the bot to promote themselves.
func CheckGrantable(c *bot.Client, guildID snowflake.ID, member discord.Member, roleID snowflake.ID) error {
	if err := CheckAssignable(c, guildID, roleID); err != nil {
		return err
	}
	if g, ok := c.Caches.Guild(guildID); ok && g.OwnerID == member.User.ID {
		return nil
	}
	if role, _ := c.Caches.Role(guildID, roleID); HighestRolePosition(c, guildID, member.RoleIDs) <= role.Position {
		return Errorf("%s isn't below your own highest role, so you can't have me hand it out.", discord.RoleMention(roleID))
	}
	return nil
}

// CheckPostable verifies the bot can post embeds in channelID.
func CheckPostable(c *bot.Client, guildID, channelID snowflake.ID) error {
	const need = discord.PermissionViewChannel | discord.PermissionSendMessages | discord.PermissionEmbedLinks
	ch, ok := c.Caches.Channel(channelID)
	self, selfOK := c.Caches.SelfMember(guildID)
	if !ok || selfOK && !c.Caches.MemberPermissionsInChannel(ch, self).Has(need) {
		return Errorf("I can't post in %s. Give my role **View Channel**, **Send Messages** and **Embed Links** there first.", discord.ChannelMention(channelID))
	}
	return nil
}

// CheckCanRemove verifies the bot can delete other people's messages.
func CheckCanRemove(c *bot.Client, guildID snowflake.ID) error {
	if self, ok := c.Caches.SelfMember(guildID); ok && !c.Caches.MemberPermissions(self).Has(discord.PermissionManageMessages) {
		return Errorf("I need the **Manage Messages** permission for that.")
	}
	return nil
}

var customEmoji = regexp.MustCompile(`^<(a?):([A-Za-z0-9_]+):(\d+)>$`)

// ParseEmoji parses a unicode emoji or a custom emoji mention (<:name:id>) for components.
func ParseEmoji(s string) (*discord.ComponentEmoji, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, false
	}
	if m := customEmoji.FindStringSubmatch(s); m != nil {
		id, err := snowflake.Parse(m[3])
		if err != nil {
			return nil, false
		}
		return &discord.ComponentEmoji{ID: id, Name: m[2], Animated: m[1] == "a"}, true
	}
	ascii := func(r rune) bool { return r <= unicode.MaxASCII }
	if len([]rune(s)) > 8 || strings.ContainsFunc(s, func(r rune) bool { return ascii(r) && unicode.IsLetter(r) }) || // not a single (possibly composed) emoji
		!strings.ContainsFunc(s, func(r rune) bool { return !ascii(r) }) { // "1", though 1️⃣ is one
		return nil, false
	}
	return &discord.ComponentEmoji{Name: s}, true
}

// Render replaces {key} placeholders in a template.
func Render(tpl string, vars map[string]string) string {
	pairs := make([]string, 0, len(vars)*2)
	for k, v := range vars {
		pairs = append(pairs, "{"+k+"}", v)
	}
	return strings.NewReplacer(pairs...).Replace(tpl)
}
