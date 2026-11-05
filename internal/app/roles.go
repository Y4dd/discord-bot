package app

import (
	"regexp"
	"strings"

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
	if len([]rune(s)) > 8 { // not a single (possibly composed) emoji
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
