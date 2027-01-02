// Package core provides /help, /setup, /timezone and the /config command for per-guild settings.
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

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/guildcfg"
)

type Module struct {
	app     *app.App
	setupMu app.GuildLocks // one recommended setup at a time per server, so a double click can't create channels twice
	// Modules are the features /help lists. Set by modules.All.
	Modules []app.Module
}

func New(a *app.App) *Module { return &Module{app: a} }

func (m *Module) Name() string { return "core" }

var textChannels = []discord.ChannelType{discord.ChannelTypeGuildText, discord.ChannelTypeGuildNews}

func channelOpt(name, desc string, required bool) discord.ApplicationCommandOption {
	return discord.ApplicationCommandOptionChannel{Name: name, Description: desc, Required: required, ChannelTypes: textChannels}
}

func (m *Module) Commands() []discord.ApplicationCommandCreate {
	return []discord.ApplicationCommandCreate{
		discord.SlashCommandCreate{Name: "help", Description: "What I can do and the commands you can use", Contexts: app.GuildOnly},
		discord.SlashCommandCreate{
			Name: "setup", Description: "Set up this server with recommended settings in one click",
			Contexts: app.GuildOnly, DefaultMemberPermissions: app.Perms(discord.PermissionManageGuild),
		},
		discord.SlashCommandCreate{
			Name: "timezone", Description: "Your personal timezone, used when you type dates (events, reminders)",
			Contexts: app.GuildOnly,
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionSubCommand{Name: "set", Description: "Set your timezone",
					Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionString{
						Name: "timezone", Description: "Start typing a city, e.g. Amman, London, New_York", Required: true, Autocomplete: true}}},
				discord.ApplicationCommandOptionSubCommand{Name: "show", Description: "Show your timezone and the server's"},
				discord.ApplicationCommandOptionSubCommand{Name: "clear", Description: "Forget your timezone (use the server's)"},
			},
		},
		discord.SlashCommandCreate{
			Name:                     "config",
			Description:              "Change one setting at a time (start with /setup)",
			Contexts:                 app.GuildOnly,
			DefaultMemberPermissions: app.Perms(discord.PermissionManageGuild),
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionSubCommand{Name: "view", Description: "Show the current configuration"},
				discord.ApplicationCommandOptionSubCommand{
					Name: "timezone", Description: "Default timezone for events, reminders and birthdays",
					Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionString{
						Name: "timezone", Description: "IANA timezone, e.g. Asia/Amman or America/New_York", Required: true, Autocomplete: true}},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "modlog", Description: "Set the moderation log channel",
					Options: []discord.ApplicationCommandOption{channelOpt("channel", "Channel for mod logs (leave out to turn off)", false)},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "memberlog", Description: "Log who joins and leaves",
					Options: []discord.ApplicationCommandOption{channelOpt("channel", "Channel for the log (leave out to turn off)", false)},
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
					Name: "automod", Description: "Remove unwanted messages and warn who posted them (no options: turn off)",
					Options: []discord.ApplicationCommandOption{
						discord.ApplicationCommandOptionBool{Name: "spam", Description: "Message floods, repeated messages and mass mentions"},
						discord.ApplicationCommandOptionBool{Name: "invites", Description: "Invite links to other servers"},
					},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "welcome", Description: "Welcome and goodbye messages (no options: turn off)",
					Options: []discord.ApplicationCommandOption{
						channelOpt("channel", "Channel for welcome and goodbye messages", false),
						discord.ApplicationCommandOptionString{Name: "message", Description: "Can use {user} {username} {server} {count}", MaxLength: app.Ptr(1500)},
						discord.ApplicationCommandOptionString{Name: "goodbye", Description: "Can use {username} {server} {count}", MaxLength: app.Ptr(1500)},
					},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "autorole", Description: "Toggle a role given to every new member",
					Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionRole{Name: "role", Description: "Role to toggle", Required: true}},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "verify", Description: "Role granted by the verification button",
					Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionRole{Name: "role", Description: "Verified role (leave out to turn off)"}},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "starboard", Description: "Repost popular messages to a channel (no options: turn off)",
					Options: []discord.ApplicationCommandOption{
						channelOpt("channel", "Starboard channel", false),
						discord.ApplicationCommandOptionString{Name: "emoji", Description: "Reaction emoji (default ⭐)"},
						discord.ApplicationCommandOptionInt{Name: "threshold", Description: "Reactions needed (default 3)", MinValue: app.Ptr(1), MaxValue: app.Ptr(100)},
					},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "leveling", Description: "Turn XP and levels on or off",
					Options: []discord.ApplicationCommandOption{
						discord.ApplicationCommandOptionBool{Name: "enabled", Description: "Enable leveling", Required: true},
						channelOpt("channel", "Channel for level-up messages (at first: where they leveled up)", false),
					},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "level-reward", Description: "Give a role at a level (leave out the role to remove it)",
					Options: []discord.ApplicationCommandOption{
						discord.ApplicationCommandOptionInt{Name: "level", Description: "Level", MinValue: app.Ptr(1), MaxValue: app.Ptr(500), Required: true},
						discord.ApplicationCommandOptionRole{Name: "role", Description: "Reward role"},
					},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "tickets", Description: "Set who answers support tickets",
					Options: []discord.ApplicationCommandOption{
						discord.ApplicationCommandOptionRole{Name: "support_role", Description: "Role added to every ticket", Required: true},
						channelOpt("log_channel", "Channel for ticket transcripts", false),
					},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "birthdays", Description: "Birthday announcements (no options: turn off)",
					Options: []discord.ApplicationCommandOption{
						channelOpt("channel", "Announcement channel", false),
						discord.ApplicationCommandOptionRole{Name: "role", Description: "Role given for the day"},
					},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "dj", Description: "Limit music to a DJ role (no options: everyone can use it)",
					Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionRole{Name: "role", Description: "Role that can play and control music"}},
				},
			},
		},
	}
}

func (m *Module) Register(r handler.Router) {
	r.SlashCommand("/help", m.help)
	r.SlashCommand("/setup", m.setup)
	r.ButtonComponent("/setup/apply", m.applySetup)
	r.Route("/timezone", func(r handler.Router) {
		r.SlashCommand("/set", m.setTimezone)
		r.SlashCommand("/show", m.showTimezone)
		r.SlashCommand("/clear", m.clearTimezone)
		r.Autocomplete("/set", app.TimezoneAutocomplete("timezone"))
	})
	r.Route("/config", func(r handler.Router) {
		r.SlashCommand("/view", m.view)
		r.SlashCommand("/timezone", m.update(func(d discord.SlashCommandInteractionData, _ *handler.CommandEvent, s *guildcfg.Settings) error {
			tz := strings.TrimSpace(d.String("timezone"))
			if !app.ValidTimezone(tz) {
				return app.Errorf("Unknown timezone %q. Pick one from the list or use an IANA name like `Europe/Berlin`.", tz)
			}
			s.Timezone = tz
			return nil
		}))
		r.Autocomplete("/timezone", app.TimezoneAutocomplete("timezone"))
		r.SlashCommand("/modlog", m.update(func(d discord.SlashCommandInteractionData, e *handler.CommandEvent, s *guildcfg.Settings) error {
			s.ModLogChannel = d.Snowflake("channel")
			return m.postable(d, e, "channel")
		}))
		r.SlashCommand("/memberlog", m.update(func(d discord.SlashCommandInteractionData, e *handler.CommandEvent, s *guildcfg.Settings) error {
			s.MemberLogChannel = d.Snowflake("channel")
			return m.postable(d, e, "channel")
		}))
		r.SlashCommand("/warn-escalation", m.update(func(d discord.SlashCommandInteractionData, _ *handler.CommandEvent, s *guildcfg.Settings) error {
			s.WarnTimeoutAt, s.WarnTimeoutMinutes, s.WarnBanAt = d.Int("timeout_at"), d.Int("timeout_minutes"), d.Int("ban_at")
			if s.WarnBanAt > 0 && s.WarnTimeoutAt >= s.WarnBanAt {
				return app.Errorf("`timeout_at` must be lower than `ban_at`.")
			}
			return nil
		}))
		r.SlashCommand("/automod", m.update(func(d discord.SlashCommandInteractionData, e *handler.CommandEvent, s *guildcfg.Settings) error {
			if len(d.Options) == 0 {
				s.AutomodSpam, s.AutomodInvites = false, false
			}
			if on, ok := d.OptBool("spam"); ok {
				s.AutomodSpam = on
			}
			if on, ok := d.OptBool("invites"); ok {
				s.AutomodInvites = on
			}
			if s.AutomodSpam || s.AutomodInvites {
				return app.CheckCanRemove(m.app.Client, *e.GuildID())
			}
			return nil
		}))
		// Options that are left out keep their value, so changing one never resets the others.
		// Leaving out all of them turns the feature off.
		r.SlashCommand("/welcome", m.update(func(d discord.SlashCommandInteractionData, e *handler.CommandEvent, s *guildcfg.Settings) error {
			if len(d.Options) == 0 {
				s.WelcomeChannel = 0
				return nil
			}
			if id, ok := d.OptSnowflake("channel"); ok {
				s.WelcomeChannel = id
			}
			if v, ok := d.OptString("message"); ok {
				s.WelcomeMessage = v
			}
			if v, ok := d.OptString("goodbye"); ok {
				s.GoodbyeMessage = v
			}
			return m.needChannel(d, e, s.WelcomeChannel)
		}))
		r.SlashCommand("/autorole", m.update(func(d discord.SlashCommandInteractionData, e *handler.CommandEvent, s *guildcfg.Settings) error {
			id := d.Snowflake("role")
			if i := slices.Index(s.AutoRoles, id); i >= 0 {
				s.AutoRoles = slices.Delete(s.AutoRoles, i, i+1)
				return nil
			}
			s.AutoRoles = append(s.AutoRoles, id)
			return m.grantable(d, e)
		}))
		r.SlashCommand("/verify", m.update(func(d discord.SlashCommandInteractionData, e *handler.CommandEvent, s *guildcfg.Settings) error {
			s.VerifyRole = d.Snowflake("role")
			return m.grantable(d, e)
		}))
		r.SlashCommand("/starboard", m.update(func(d discord.SlashCommandInteractionData, e *handler.CommandEvent, s *guildcfg.Settings) error {
			if len(d.Options) == 0 {
				s.StarboardChannel = 0
				return nil
			}
			if id, ok := d.OptSnowflake("channel"); ok {
				s.StarboardChannel = id
			}
			if v, ok := d.OptString("emoji"); ok {
				if _, ok := app.ParseEmoji(v); !ok {
					return app.Errorf("That doesn't look like a single emoji.")
				}
				s.StarboardEmoji = strings.TrimSpace(v)
			}
			if v, ok := d.OptInt("threshold"); ok {
				s.StarboardThreshold = v
			}
			return m.needChannel(d, e, s.StarboardChannel)
		}))
		r.SlashCommand("/leveling", m.update(func(d discord.SlashCommandInteractionData, e *handler.CommandEvent, s *guildcfg.Settings) error {
			s.LevelingEnabled = d.Bool("enabled")
			if id, ok := d.OptSnowflake("channel"); ok {
				s.LevelUpChannel = id
			}
			return m.postable(d, e, "channel")
		}))
		r.SlashCommand("/level-reward", m.update(func(d discord.SlashCommandInteractionData, e *handler.CommandEvent, s *guildcfg.Settings) error {
			level := d.Int("level")
			if role, ok := d.OptRole("role"); ok {
				if s.LevelRewards == nil {
					s.LevelRewards = map[int]snowflake.ID{}
				}
				s.LevelRewards[level] = role.ID
			} else {
				delete(s.LevelRewards, level)
			}
			return m.grantable(d, e)
		}))
		r.SlashCommand("/tickets", m.update(func(d discord.SlashCommandInteractionData, e *handler.CommandEvent, s *guildcfg.Settings) error {
			s.TicketSupportRole = d.Snowflake("support_role")
			if id, ok := d.OptSnowflake("log_channel"); ok {
				s.TicketLogChannel = id
			}
			return m.postable(d, e, "log_channel")
		}))
		r.SlashCommand("/birthdays", m.update(func(d discord.SlashCommandInteractionData, e *handler.CommandEvent, s *guildcfg.Settings) error {
			if len(d.Options) == 0 {
				s.BirthdayChannel, s.BirthdayRole = 0, 0
				return nil
			}
			if id, ok := d.OptSnowflake("channel"); ok {
				s.BirthdayChannel = id
			}
			if id, ok := d.OptSnowflake("role"); ok {
				s.BirthdayRole = id
			}
			if err := m.needChannel(d, e, s.BirthdayChannel); err != nil {
				return err
			}
			return m.grantable(d, e)
		}))
		r.SlashCommand("/dj", m.update(func(d discord.SlashCommandInteractionData, e *handler.CommandEvent, s *guildcfg.Settings) error {
			s.DJRole, s.MusicOpen = d.Snowflake("role"), false
			if s.DJRole == *e.GuildID() { // @everyone
				s.DJRole = 0
			}
			return nil
		}))
	})
}

// postable checks that the bot can post in the channel picked for option, if there is one.
func (m *Module) postable(d discord.SlashCommandInteractionData, e *handler.CommandEvent, option string) error {
	if id, ok := d.OptSnowflake(option); ok {
		return app.CheckPostable(m.app.Client, *e.GuildID(), id)
	}
	return nil
}

// needChannel is postable for features that do nothing until a channel is set.
func (m *Module) needChannel(d discord.SlashCommandInteractionData, e *handler.CommandEvent, current snowflake.ID) error {
	if current == 0 {
		return app.Errorf("Pick a `channel` too, so I know where to post.")
	}
	return m.postable(d, e, "channel")
}

// grantable checks the role picked for the "role" option, if there is one.
func (m *Module) grantable(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if id, ok := d.OptSnowflake("role"); ok {
		return app.CheckGrantable(m.app.Client, *e.GuildID(), e.Member().Member, id)
	}
	return nil
}

// update wraps a settings mutation into a command handler that persists it and shows the new config.
func (m *Module) update(fn func(discord.SlashCommandInteractionData, *handler.CommandEvent, *guildcfg.Settings) error) handler.SlashCommandHandler {
	return func(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
		guildID := *e.GuildID()
		var fnErr error
		cfg, err := m.app.Settings.Update(e.Ctx, guildID, func(s *guildcfg.Settings) {
			// Update always persists, so mutate a copy and only keep it if validation passes.
			cp := s.Clone()
			if fnErr = fn(d, e, &cp); fnErr == nil {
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
	template := func(v, def string) string {
		if v == "" {
			return def + " *(default)*"
		}
		return app.Truncate(v, 200)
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
	onOff := map[bool]string{true: "on", false: "off"}
	leveling := "disabled"
	if s.LevelingEnabled {
		leveling = "enabled, announcements: " + ch(s.LevelUpChannel)
	}

	fields := []discord.EmbedField{
		{Name: "General", Value: fmt.Sprintf("Timezone: %s (now %s)", s.TZName(), time.Now().In(s.Loc()).Format("Mon 15:04"))},
		{Name: "Moderation", Value: "Mod log: " + ch(s.ModLogChannel) + "\nJoin and leave log: " + ch(s.MemberLogChannel) + "\nEscalation: " + escalation +
			"\nAutomod: spam " + onOff[s.AutomodSpam] + ", invites to other servers " + onOff[s.AutomodInvites]},
		{Name: "Onboarding", Value: "Welcome channel: " + ch(s.WelcomeChannel) +
			"\nWelcome: " + template(s.WelcomeMessage, guildcfg.DefaultWelcomeMessage) +
			"\nGoodbye: " + template(s.GoodbyeMessage, guildcfg.DefaultGoodbyeMessage) +
			"\nAuto roles: " + autoRoles + "\nVerify role: " + role(s.VerifyRole)},
		{Name: "Engagement", Value: fmt.Sprintf("Starboard: %s (%s × %d)\nLeveling: %s\nRewards: %s",
			ch(s.StarboardChannel), s.StarEmoji(), s.StarThreshold(), leveling, rewards)},
		{Name: "Utility", Value: "Ticket support: " + role(s.TicketSupportRole) + ", log: " + ch(s.TicketLogChannel) +
			"\nBirthdays: " + ch(s.BirthdayChannel) + ", role: " + role(s.BirthdayRole)},
		{Name: "Music", Value: "Access: " + musicAccess(s) + "\nDJ role: " + role(s.DJRole)},
	}
	for i := range fields {
		fields[i].Value = app.Truncate(fields[i].Value, 1024) // Discord's limit; many reward roles can pass it
	}
	return discord.Embed{Title: "Server configuration", Color: app.ColorInfo, Fields: fields}
}

func musicAccess(s guildcfg.Settings) string {
	switch {
	case s.MusicOpen || s.DJRole == 0:
		return "everyone"
	default:
		return "DJ role and admins"
	}
}

func (m *Module) setTimezone(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	tz := strings.TrimSpace(d.String("timezone"))
	if !app.ValidTimezone(tz) {
		return app.Errorf("Unknown timezone %q. Pick one from the list, or use an IANA name like `Europe/Berlin`.", tz)
	}
	if err := m.app.Users.SetTimezone(e.Ctx, e.User().ID, tz); err != nil {
		return err
	}
	now := time.Now().In(app.LoadLocation(tz))
	return e.CreateMessage(app.Success("Your timezone is now **%s** (it's %s there). Dates you type for events and reminders will use it.",
		tz, now.Format("Mon 15:04")))
}

func (m *Module) showTimezone(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	personal, err := m.app.Users.Timezone(e.Ctx, e.User().ID)
	if err != nil {
		return err
	}
	cfg, err := m.app.Settings.Get(e.Ctx, *e.GuildID())
	if err != nil {
		return err
	}
	line := func(tz string) string {
		return fmt.Sprintf("**%s** (now %s)", tz, time.Now().In(app.LoadLocation(tz)).Format("Mon 15:04"))
	}
	mine := "*not set*, so the server's is used. Set it with `/timezone set`."
	if personal != "" {
		mine = line(personal)
	}
	return e.CreateMessage(app.Ephemeral("Your timezone: %s\nServer timezone: %s", mine, line(cfg.TZName())))
}

func (m *Module) clearTimezone(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if err := m.app.Users.SetTimezone(e.Ctx, e.User().ID, ""); err != nil {
		return err
	}
	return e.CreateMessage(app.Success("Cleared. The server's timezone will be used for your dates."))
}
