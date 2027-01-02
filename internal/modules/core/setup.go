package core

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/guildcfg"
)

// step is one change the recommended setup makes.
type step struct {
	text string
	// create, if set, is a channel to create first. Its ID is handed to set.
	create *discord.GuildTextChannelCreate
	set    func(s *guildcfg.Settings, created snowflake.ID)
}

// recommended lists what the recommended setup would change. It only fills in what isn't configured
// yet. system is the server's system channel (0 = none) and tz the timezone of whoever runs it.
func recommended(s guildcfg.Settings, guildID, botID, system snowflake.ID, tz string) []step {
	// hidden keeps @everyone from using perms in a new channel, but not the bot.
	hidden := func(perms discord.Permissions) []discord.PermissionOverwrite {
		return []discord.PermissionOverwrite{
			discord.RolePermissionOverwrite{RoleID: guildID, Deny: perms},
			discord.MemberPermissionOverwrite{UserID: botID, Allow: discord.PermissionViewChannel | discord.PermissionSendMessages | discord.PermissionEmbedLinks},
		}
	}
	var steps []step
	add := func(missing bool, st step) {
		if missing {
			steps = append(steps, st)
		}
	}
	add(s.Timezone == "" && tz != "", step{text: "Use your timezone, **" + tz + "**, as the server's",
		set: func(s *guildcfg.Settings, _ snowflake.ID) { s.Timezone = tz }})
	add(s.ModLogChannel == 0, step{text: "Create a private **#mod-log** channel (admins only, until you add your moderators) and log moderation there",
		create: &discord.GuildTextChannelCreate{Name: "mod-log", Topic: "Moderation cases", PermissionOverwrites: hidden(discord.PermissionViewChannel)},
		set:    func(s *guildcfg.Settings, id snowflake.ID) { s.ModLogChannel = id }})
	add(s.WarnTimeoutAt == 0 && s.WarnBanAt == 0, step{text: "Time members out for 1 hour when they reach 3 warnings",
		set: func(s *guildcfg.Settings, _ snowflake.ID) { s.WarnTimeoutAt, s.WarnTimeoutMinutes = 3, 60 }})
	add(s.WelcomeChannel == 0 && system != 0, step{text: "Welcome new members in " + discord.ChannelMention(system),
		set: func(s *guildcfg.Settings, _ snowflake.ID) { s.WelcomeChannel = system }})
	add(s.BirthdayChannel == 0 && system != 0, step{text: "Announce birthdays in " + discord.ChannelMention(system),
		set: func(s *guildcfg.Settings, _ snowflake.ID) { s.BirthdayChannel = system }})
	add(s.StarboardChannel == 0, step{text: "Create a **#starboard** channel for messages that get " + fmt.Sprint(s.StarThreshold()) + " " + s.StarEmoji(),
		create: &discord.GuildTextChannelCreate{Name: "starboard", Topic: "Popular messages", PermissionOverwrites: hidden(discord.PermissionSendMessages)},
		set:    func(s *guildcfg.Settings, id snowflake.ID) { s.StarboardChannel = id }})
	add(!s.LevelingEnabled, step{text: "Turn on XP and levels for chatting",
		set: func(s *guildcfg.Settings, _ snowflake.ID) { s.LevelingEnabled = true }})
	return steps
}

// plan is recommended for a server, with userID running the setup.
func (m *Module) plan(ctx context.Context, guildID, userID snowflake.ID) ([]step, error) {
	cfg, err := m.app.Settings.Get(ctx, guildID)
	if err != nil {
		return nil, err
	}
	tz, err := m.app.Users.Timezone(ctx, userID)
	if err != nil {
		return nil, err
	}
	var system snowflake.ID
	if g, ok := m.app.Client.Caches.Guild(guildID); ok {
		system = m.systemChannel(g.Guild)
	}
	return recommended(cfg, guildID, m.app.Client.ID(), system, tz), nil
}

// systemChannel returns where Discord posts join messages, or 0 if there is none the bot can post in.
func (m *Module) systemChannel(g discord.Guild) snowflake.ID {
	if g.SystemChannelID == nil || app.CheckPostable(m.app.Client, g.ID, *g.SystemChannelID) != nil {
		return 0
	}
	return *g.SystemChannelID
}

func (m *Module) extras() string {
	text := "**Ready without setup:** music, playlists, polls, reminders, events, giveaways and moderation.\n" +
		"**Optional extras**\n" +
		"`/config dj` limit music to a role\n" +
		"`/config tickets`, then `/ticket panel` for private support threads\n" +
		"`/config automod` removes spam and invites to other servers\n" +
		"`/config memberlog` log who joins and leaves\n" +
		"`/config verify`, then `/verify-panel` to let members in with a button\n" +
		"`/rolepanel create` for roles members pick themselves\n" +
		"`/config view` shows every setting"
	if m.app.Config.WebEnabled() {
		text += ", and the dashboard can change them: " + m.app.Config.WebURL
	}
	return text
}

func (m *Module) setup(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	steps, err := m.plan(e.Ctx, *e.GuildID(), e.User().ID)
	if err != nil {
		return err
	}
	if len(steps) == 0 {
		return e.CreateMessage(discord.MessageCreate{Flags: discord.MessageFlagEphemeral, Embeds: []discord.Embed{{
			Title: "Setup", Description: "✅ Everything recommended is already set up.\n\n" + m.extras(), Color: app.ColorSuccess}}})
	}
	var b strings.Builder
	for _, s := range steps {
		b.WriteString("• " + s.text + "\n")
	}
	return e.CreateMessage(discord.MessageCreate{
		Embeds: []discord.Embed{{Title: "Setup", Color: app.ColorInfo,
			Description: "**The button below will:**\n" + b.String() + "Nothing you've already configured changes.\n\n" + m.extras()}},
		Components: []discord.LayoutComponent{discord.NewActionRow(discord.NewSuccessButton("Use recommended settings", "/setup/apply"))},
		Flags:      discord.MessageFlagEphemeral,
	})
}

func (m *Module) applySetup(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	if !e.Member().Permissions.Has(discord.PermissionManageGuild) {
		return app.Errorf("You need **Manage Server** to set me up.")
	}
	if err := e.DeferUpdateMessage(); err != nil {
		return err
	}
	defer m.setupMu.Lock(*e.GuildID())()
	steps, err := m.plan(e.Ctx, *e.GuildID(), e.User().ID)
	if err != nil {
		return err
	}
	guildID := *e.GuildID()
	var b strings.Builder
	failed := false
	for _, s := range steps {
		var created snowflake.ID
		if s.create != nil {
			ch, err := e.Client().Rest.CreateGuildChannel(guildID, *s.create, rest.WithReason("/setup by "+e.User().Username))
			if err != nil {
				m.app.Logger.Warn("setup: create channel", slog.Any("err", err), slog.String("guild", guildID.String()))
				b.WriteString("❌ " + s.text + ": " + app.Explain(err).Message + "\n")
				failed = true
				continue
			}
			created = ch.ID()
		}
		// Saved one by one, so a failure later on doesn't lose track of a channel that was created.
		if _, err := m.app.Settings.Update(e.Ctx, guildID, func(cfg *guildcfg.Settings) { s.set(cfg, created) }); err != nil {
			if created != 0 { // the next /setup creates another
				_ = e.Client().Rest.DeleteChannel(created)
			}
			return err
		}
		b.WriteString("✅ " + s.text + "\n")
	}
	embed := discord.Embed{Title: "Setup finished", Color: app.ColorSuccess}
	if failed {
		embed.Title, embed.Color = "Setup partly finished", app.ColorWarn
		b.WriteString("To create channels I need **Manage Channels**. Then run `/setup` again.\n")
	}
	embed.Description = b.String() + "\n" + m.extras()
	_, err = e.UpdateInteractionResponse(discord.MessageUpdate{Embeds: &[]discord.Embed{embed}, Components: &[]discord.LayoutComponent{}})
	return err
}

func (m *Module) Listeners() []bot.EventListener {
	return []bot.EventListener{
		app.AsyncListener(m.app.Logger, m.onGuildJoin),
		app.AsyncListener(m.app.Logger, func(e *events.GuildChannelDelete) {
			m.forget(e.GuildID, []snowflake.ID{e.ChannelID}, "The channel **#"+e.Channel.Name()+"** was deleted, and I was using it")
		}),
		app.AsyncListener(m.app.Logger, func(e *events.RoleDelete) {
			m.forget(e.GuildID, []snowflake.ID{e.RoleID}, "The role **"+e.Role.Name+"** was deleted, and I was using it")
		}),
		app.AsyncListener(m.app.Logger, m.forgetMissing),
	}
}

// forgetMissing handles channels and roles that were deleted while the bot was offline.
func (m *Module) forgetMissing(e *events.GuildReady) {
	cfg, err := m.app.Settings.Get(context.Background(), e.GuildID)
	if err != nil {
		m.app.Logger.Error("look for deleted channels and roles", slog.Any("err", err), slog.String("guild", e.GuildID.String()))
		return
	}
	var gone []snowflake.ID
	cfg.Forget(func(id snowflake.ID) bool {
		_, isChannel := m.app.Client.Caches.Channel(id)
		_, isRole := m.app.Client.Caches.Role(e.GuildID, id)
		if !isChannel && !isRole {
			// Only a 404 counts: a channel can also be missing here because the bot may not see it.
			if _, err := m.app.Client.Rest.GetChannel(id); app.IsNotFound(err) {
				gone = append(gone, id)
			}
		}
		return false
	})
	if len(gone) > 0 {
		m.forget(e.GuildID, gone, "Something I was using was deleted while I was offline")
	}
}

// forget clears the settings that used deleted channels or roles and reports it in the mod log. Left alone, they
// would look configured while doing nothing.
func (m *Module) forget(guildID snowflake.ID, ids []snowflake.ID, what string) {
	ctx := context.Background()
	gone := func(id snowflake.ID) bool { return slices.Contains(ids, id) }
	cfg, err := m.app.Settings.Get(ctx, guildID)
	if err == nil && len(cfg.Forget(gone)) == 0 {
		return
	}
	var changes []string
	if err == nil {
		cfg, err = m.app.Settings.Update(ctx, guildID, func(s *guildcfg.Settings) { changes = s.Forget(gone) })
	}
	if err != nil {
		m.app.Logger.Error("forget deleted channel or role", slog.Any("err", err), slog.String("guild", guildID.String()))
		return
	}
	if cfg.ModLogChannel == 0 {
		return
	}
	if _, err := m.app.Client.Rest.CreateMessage(cfg.ModLogChannel, discord.MessageCreate{
		Embeds: []discord.Embed{{Title: "Settings changed", Color: app.ColorWarn,
			Description: what + ":\n• " + strings.Join(changes, "\n• ") + "\n\nUse `/config` to pick another one."}},
		AllowedMentions: &discord.AllowedMentions{},
	}); err != nil {
		m.app.Logger.Warn("report deleted channel or role", slog.Any("err", err), slog.String("guild", guildID.String()))
	}
}

// onGuildJoin says hello in a server the bot was just added to.
func (m *Module) onGuildJoin(e *events.GuildJoin) {
	channel := m.systemChannel(e.Guild.Guild)
	if channel == 0 {
		return
	}
	_, err := m.app.Client.Rest.CreateMessage(channel, discord.MessageCreate{Embeds: []discord.Embed{{
		Title: "Hi, I'm Jester 🃏", Color: app.ColorInfo,
		Description: "I do music, events, moderation, levels and more. Join a voice channel and try `/play`, or see everything with `/help`.\n\n" +
			"**Admins:** run `/setup` to get recommended settings in one click.",
	}}})
	if err != nil {
		m.app.Logger.Warn("greet new server", slog.Any("err", err), slog.String("guild", e.GuildID.String()))
	}
}
