// Package core provides /ping and the /config command for per-guild settings.
package core

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"

	"github.com/amjadw/discord-bot/internal/app"
	"github.com/amjadw/discord-bot/internal/guildcfg"
)

type Module struct{ app *app.App }

func New(a *app.App) *Module { return &Module{app: a} }

func (m *Module) Name() string { return "core" }

var textChannels = []discord.ChannelType{discord.ChannelTypeGuildText, discord.ChannelTypeGuildNews}

func channelOpt(name, desc string, required bool) discord.ApplicationCommandOption {
	return discord.ApplicationCommandOptionChannel{Name: name, Description: desc, Required: required, ChannelTypes: textChannels}
}

func (m *Module) Commands() []discord.ApplicationCommandCreate {
	return []discord.ApplicationCommandCreate{
		discord.SlashCommandCreate{Name: "ping", Description: "Check the bot's latency"},
		discord.SlashCommandCreate{
			Name:                     "config",
			Description:              "Configure the bot for this server",
			Contexts:                 app.GuildOnly,
			DefaultMemberPermissions: app.Perms(discord.PermissionManageGuild),
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionSubCommand{Name: "view", Description: "Show the current configuration"},
				discord.ApplicationCommandOptionSubCommand{
					Name: "modlog", Description: "Set the moderation log channel",
					Options: []discord.ApplicationCommandOption{channelOpt("channel", "Channel for mod logs (omit to disable)", false)},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "warn-escalation", Description: "Automatic punishment after N active warnings (0 disables)",
					Options: []discord.ApplicationCommandOption{
						discord.ApplicationCommandOptionInt{Name: "timeout_at", Description: "Warnings before a timeout", MinValue: app.Ptr(0), Required: true},
						discord.ApplicationCommandOptionInt{Name: "timeout_minutes", Description: "Timeout length in minutes", MinValue: app.Ptr(1), MaxValue: app.Ptr(40320), Required: true},
						discord.ApplicationCommandOptionInt{Name: "ban_at", Description: "Warnings before a ban", MinValue: app.Ptr(0), Required: true},
					},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "welcome", Description: "Welcome messages. Placeholders: {user} {username} {server} {count}",
					Options: []discord.ApplicationCommandOption{
						channelOpt("channel", "Channel for welcome/goodbye messages (omit to disable)", false),
						discord.ApplicationCommandOptionString{Name: "message", Description: "Welcome message template", MaxLength: app.Ptr(1500)},
						discord.ApplicationCommandOptionString{Name: "goodbye", Description: "Goodbye message template", MaxLength: app.Ptr(1500)},
					},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "autorole", Description: "Toggle a role given to every new member",
					Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionRole{Name: "role", Description: "Role to toggle", Required: true}},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "verify", Description: "Role granted by the verification button",
					Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionRole{Name: "role", Description: "Verified role (omit to disable)"}},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "starboard", Description: "Configure the starboard",
					Options: []discord.ApplicationCommandOption{
						channelOpt("channel", "Starboard channel (omit to disable)", false),
						discord.ApplicationCommandOptionString{Name: "emoji", Description: "Reaction emoji (default ⭐)"},
						discord.ApplicationCommandOptionInt{Name: "threshold", Description: "Reactions needed (default 3)", MinValue: app.Ptr(1), MaxValue: app.Ptr(100)},
					},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "leveling", Description: "Configure XP and levels",
					Options: []discord.ApplicationCommandOption{
						discord.ApplicationCommandOptionBool{Name: "enabled", Description: "Enable leveling", Required: true},
						channelOpt("channel", "Channel for level-up messages (default: where they leveled up)", false),
					},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "level-reward", Description: "Grant a role at a level (omit role to remove)",
					Options: []discord.ApplicationCommandOption{
						discord.ApplicationCommandOptionInt{Name: "level", Description: "Level", MinValue: app.Ptr(1), MaxValue: app.Ptr(500), Required: true},
						discord.ApplicationCommandOptionRole{Name: "role", Description: "Reward role"},
					},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "tickets", Description: "Configure support tickets",
					Options: []discord.ApplicationCommandOption{
						discord.ApplicationCommandOptionRole{Name: "support_role", Description: "Role added to every ticket", Required: true},
						channelOpt("log_channel", "Channel for ticket transcripts", false),
					},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "birthdays", Description: "Configure birthday announcements",
					Options: []discord.ApplicationCommandOption{
						channelOpt("channel", "Announcement channel (omit to disable)", false),
						discord.ApplicationCommandOptionRole{Name: "role", Description: "Role given for the day"},
					},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "dj", Description: "Restrict queue-controlling music commands to a role",
					Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionRole{Name: "role", Description: "DJ role (omit to allow everyone)"}},
				},
			},
		},
	}
}

func (m *Module) Register(r handler.Router) {
	r.SlashCommand("/ping", m.ping)
	r.Route("/config", func(r handler.Router) {
		r.SlashCommand("/view", m.view)
		r.SlashCommand("/modlog", m.update(func(d discord.SlashCommandInteractionData, s *guildcfg.Settings) error {
			s.ModLogChannel = d.Snowflake("channel")
			return nil
		}))
		r.SlashCommand("/warn-escalation", m.update(func(d discord.SlashCommandInteractionData, s *guildcfg.Settings) error {
			s.WarnTimeoutAt, s.WarnTimeoutMinutes, s.WarnBanAt = d.Int("timeout_at"), d.Int("timeout_minutes"), d.Int("ban_at")
			if s.WarnBanAt > 0 && s.WarnTimeoutAt >= s.WarnBanAt {
				return app.Errorf("`timeout_at` must be lower than `ban_at`.")
			}
			return nil
		}))
		r.SlashCommand("/welcome", m.update(func(d discord.SlashCommandInteractionData, s *guildcfg.Settings) error {
			s.WelcomeChannel = d.Snowflake("channel")
			if v, ok := d.OptString("message"); ok {
				s.WelcomeMessage = v
			}
			if v, ok := d.OptString("goodbye"); ok {
				s.GoodbyeMessage = v
			}
			return nil
		}))
		r.SlashCommand("/autorole", m.update(func(d discord.SlashCommandInteractionData, s *guildcfg.Settings) error {
			role := d.Role("role")
			if role.Managed || role.ID == *d.GuildID() {
				return app.Errorf("That role can't be assigned.")
			}
			if i := slices.Index(s.AutoRoles, role.ID); i >= 0 {
				s.AutoRoles = slices.Delete(s.AutoRoles, i, i+1)
			} else {
				s.AutoRoles = append(s.AutoRoles, role.ID)
			}
			return nil
		}))
		r.SlashCommand("/verify", m.update(func(d discord.SlashCommandInteractionData, s *guildcfg.Settings) error {
			s.VerifyRole = d.Snowflake("role")
			return nil
		}))
		r.SlashCommand("/starboard", m.update(func(d discord.SlashCommandInteractionData, s *guildcfg.Settings) error {
			s.StarboardChannel = d.Snowflake("channel")
			if v, ok := d.OptString("emoji"); ok {
				s.StarboardEmoji = strings.TrimSpace(v)
			}
			if v, ok := d.OptInt("threshold"); ok {
				s.StarboardThreshold = v
			}
			return nil
		}))
		r.SlashCommand("/leveling", m.update(func(d discord.SlashCommandInteractionData, s *guildcfg.Settings) error {
			s.LevelingEnabled = d.Bool("enabled")
			s.LevelUpChannel = d.Snowflake("channel")
			return nil
		}))
		r.SlashCommand("/level-reward", m.update(func(d discord.SlashCommandInteractionData, s *guildcfg.Settings) error {
			level := d.Int("level")
			if role, ok := d.OptRole("role"); ok {
				if s.LevelRewards == nil {
					s.LevelRewards = map[int]snowflake.ID{}
				}
				s.LevelRewards[level] = role.ID
			} else {
				delete(s.LevelRewards, level)
			}
			return nil
		}))
		r.SlashCommand("/tickets", m.update(func(d discord.SlashCommandInteractionData, s *guildcfg.Settings) error {
			s.TicketSupportRole = d.Snowflake("support_role")
			s.TicketLogChannel = d.Snowflake("log_channel")
			return nil
		}))
		r.SlashCommand("/birthdays", m.update(func(d discord.SlashCommandInteractionData, s *guildcfg.Settings) error {
			s.BirthdayChannel = d.Snowflake("channel")
			s.BirthdayRole = d.Snowflake("role")
			return nil
		}))
		r.SlashCommand("/dj", m.update(func(d discord.SlashCommandInteractionData, s *guildcfg.Settings) error {
			s.DJRole = d.Snowflake("role")
			return nil
		}))
	})
}

func (m *Module) ping(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	latency := "n/a"
	if gw := e.Client().Gateway; gw != nil {
		latency = gw.Latency().Round(time.Millisecond).String()
	}
	return e.CreateMessage(app.Ephemeral("🏓 Pong! Gateway latency: %s", latency))
}

// update wraps a settings mutation into a command handler that persists it and shows the new config.
func (m *Module) update(fn func(discord.SlashCommandInteractionData, *guildcfg.Settings) error) handler.SlashCommandHandler {
	return func(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
		guildID := *e.GuildID()
		var fnErr error
		cfg, err := m.app.Settings.Update(e.Ctx, guildID, func(s *guildcfg.Settings) {
			// Update always persists, so mutate a copy and only keep it if validation passes.
			cp := *s
			if fnErr = fn(d, &cp); fnErr == nil {
				*s = cp
			}
		})
		if fnErr != nil {
			return fnErr
		}
		if err != nil {
			return err
		}
		return e.CreateMessage(discord.MessageCreate{
			Content: "✅ Saved.",
			Embeds:  []discord.Embed{renderSettings(cfg)},
			Flags:   discord.MessageFlagEphemeral,
		})
	}
}

func (m *Module) view(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	cfg, err := m.app.Settings.Get(e.Ctx, *e.GuildID())
	if err != nil {
		return err
	}
	return e.CreateMessage(discord.MessageCreate{Embeds: []discord.Embed{renderSettings(cfg)}, Flags: discord.MessageFlagEphemeral})
}

func renderSettings(s guildcfg.Settings) discord.Embed {
	ch := func(id snowflake.ID) string {
		if id == 0 {
			return "*not set*"
		}
		return discord.ChannelMention(id)
	}
	role := func(id snowflake.ID) string {
		if id == 0 {
			return "*not set*"
		}
		return discord.RoleMention(id)
	}
	orDefault := func(v, def string) string {
		if v == "" {
			return def + " *(default)*"
		}
		return v
	}

	autoRoles := "*none*"
	if len(s.AutoRoles) > 0 {
		parts := make([]string, len(s.AutoRoles))
		for i, id := range s.AutoRoles {
			parts[i] = role(id)
		}
		autoRoles = strings.Join(parts, " ")
	}
	rewards := "*none*"
	if len(s.LevelRewards) > 0 {
		levels := make([]int, 0, len(s.LevelRewards))
		for l := range s.LevelRewards {
			levels = append(levels, l)
		}
		sort.Ints(levels)
		parts := make([]string, len(levels))
		for i, l := range levels {
			parts[i] = fmt.Sprintf("L%d → %s", l, role(s.LevelRewards[l]))
		}
		rewards = strings.Join(parts, ", ")
	}
	escalation := "*disabled*"
	if s.WarnTimeoutAt > 0 || s.WarnBanAt > 0 {
		escalation = fmt.Sprintf("timeout %dm at %d warns, ban at %d warns (0 = off)", s.WarnTimeoutMinutes, s.WarnTimeoutAt, s.WarnBanAt)
	}
	leveling := "disabled"
	if s.LevelingEnabled {
		leveling = "enabled, announcements: " + ch(s.LevelUpChannel)
	}

	return discord.Embed{
		Title: "Server configuration",
		Color: app.ColorInfo,
		Fields: []discord.EmbedField{
			{Name: "Moderation", Value: "Mod log: " + ch(s.ModLogChannel) + "\nEscalation: " + escalation},
			{Name: "Onboarding", Value: "Welcome channel: " + ch(s.WelcomeChannel) +
				"\nWelcome: " + orDefault(s.WelcomeMessage, guildcfg.DefaultWelcomeMessage) +
				"\nGoodbye: " + orDefault(s.GoodbyeMessage, guildcfg.DefaultGoodbyeMessage) +
				"\nAuto roles: " + autoRoles + "\nVerify role: " + role(s.VerifyRole)},
			{Name: "Engagement", Value: fmt.Sprintf("Starboard: %s (%s × %d)\nLeveling: %s\nRewards: %s",
				ch(s.StarboardChannel), s.StarEmoji(), s.StarThreshold(), leveling, rewards)},
			{Name: "Utility", Value: "Ticket support: " + role(s.TicketSupportRole) + ", log: " + ch(s.TicketLogChannel) +
				"\nBirthdays: " + ch(s.BirthdayChannel) + ", role: " + role(s.BirthdayRole)},
			{Name: "Music", Value: "DJ role: " + role(s.DJRole)},
		},
	}
}
