package onboarding

import (
	"log/slog"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/guildcfg"
)

func (m *Module) logJoin(guildID snowflake.ID, cfg guildcfg.Settings, user discord.User) {
	m.logMember(guildID, cfg, user, "Joined", app.ColorSuccess,
		discord.EmbedField{Name: "Account created", Value: app.Timestamp(user.ID.Time(), "R")})
}

// logLeave also runs for kicks and bans: Discord doesn't say why someone is gone.
func (m *Module) logLeave(e *events.GuildMemberLeave, cfg guildcfg.Settings) {
	var fields []discord.EmbedField
	if at := e.Member.JoinedAt; at != nil { // unknown unless the member was cached
		fields = append(fields, discord.EmbedField{Name: "Joined", Value: app.Timestamp(*at, "R")})
	}
	if len(e.Member.RoleIDs) > 0 {
		roles := make([]string, len(e.Member.RoleIDs))
		for i, id := range e.Member.RoleIDs {
			roles[i] = discord.RoleMention(id)
		}
		fields = append(fields, discord.EmbedField{Name: "Roles", Value: app.Truncate(strings.Join(roles, " "), 1024)})
	}
	m.logMember(e.GuildID, cfg, e.User, "Left", app.ColorWarn, fields...)
}

func (m *Module) logMember(guildID snowflake.ID, cfg guildcfg.Settings, user discord.User, title string, color int, fields ...discord.EmbedField) {
	if cfg.MemberLogChannel == 0 {
		return
	}
	if _, err := m.app.Client.Rest.CreateMessage(cfg.MemberLogChannel, discord.MessageCreate{
		Embeds: []discord.Embed{{
			Author:      &discord.EmbedAuthor{Name: user.Username, IconURL: user.EffectiveAvatarURL()},
			Title:       title,
			Description: user.Mention() + " (`" + user.ID.String() + "`)",
			Color:       color, Fields: fields, Timestamp: app.Ptr(time.Now()),
		}},
		AllowedMentions: &discord.AllowedMentions{},
	}); err != nil {
		m.app.Logger.Warn("member log failed", slog.Any("err", err), slog.String("guild", guildID.String()))
	}
}
