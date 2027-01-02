// Package onboarding handles welcome/goodbye messages, the join and leave log, auto-roles and the verification gate.
package onboarding

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/guildcfg"
)

type Module struct{ app *app.App }

func New(a *app.App) *Module { return &Module{app: a} }

func (m *Module) Name() string { return "onboarding" }

func (m *Module) Commands() []discord.ApplicationCommandCreate {
	return []discord.ApplicationCommandCreate{
		discord.SlashCommandCreate{
			Name: "verify-panel", Description: "Post a verification button in this channel (set the role with /config verify)",
			Contexts: app.GuildOnly, DefaultMemberPermissions: app.Perms(discord.PermissionManageGuild),
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionString{Name: "message", Description: "Text shown above the button", MaxLength: app.Ptr(1500)},
			},
		},
		discord.SlashCommandCreate{
			Name: "welcome-test", Description: "Preview the welcome message as if you just joined",
			Contexts: app.GuildOnly, DefaultMemberPermissions: app.Perms(discord.PermissionManageGuild),
		},
	}
}

func (m *Module) Register(r handler.Router) {
	r.SlashCommand("/verify-panel", m.verifyPanel)
	r.SlashCommand("/welcome-test", m.welcomeTest)
	r.ButtonComponent("/verify", m.verify)
}

func (m *Module) Listeners() []bot.EventListener {
	return append(app.OnAdmitted(m.app.Logger, m.giveAutoRoles),
		app.AsyncListener(m.app.Logger, m.onJoin),
		app.AsyncListener(m.app.Logger, m.onLeave),
		app.AsyncListener(m.app.Logger, m.admitMissed),
		app.AsyncListener(m.app.Logger, func(e *events.GuildJoin) { m.handledUntil(e.GuildID, time.Now()) }),
	)
}

// Vars builds template variables for a member.
func Vars(user discord.User, guildName string, memberCount int) map[string]string {
	return map[string]string{
		"user":     user.Mention(),
		"username": user.EffectiveName(),
		"server":   guildName,
		"count":    fmt.Sprint(memberCount),
	}
}

func (m *Module) giveAutoRoles(e *events.GenericGuildMember) {
	guildID := e.GuildID
	cfg, err := m.app.Settings.Get(context.Background(), guildID)
	if err != nil || e.Member.User.Bot {
		return
	}
	for _, roleID := range cfg.AutoRoles {
		if err := m.app.Client.Rest.AddMemberRole(guildID, e.Member.User.ID, roleID, rest.WithReason("Auto role")); err != nil {
			m.app.Logger.Warn("auto role failed", slog.Any("err", err), slog.String("guild", guildID.String()), slog.String("role", roleID.String()))
		}
	}
}

func (m *Module) onJoin(e *events.GuildMemberJoin) {
	guildID := e.GuildID
	if at := e.Member.JoinedAt; at != nil {
		m.handledUntil(guildID, *at)
	}
	cfg, err := m.app.Settings.Get(context.Background(), guildID)
	if err != nil {
		return
	}
	m.logJoin(guildID, cfg, e.Member.User)
	if cfg.WelcomeChannel == 0 {
		return
	}
	if err := m.sendWelcome(guildID, cfg, e.Member.User); err != nil {
		m.app.Logger.Warn("welcome message failed", slog.Any("err", err), slog.String("guild", guildID.String()))
	}
}

func (m *Module) sendWelcome(guildID snowflake.ID, cfg guildcfg.Settings, user discord.User) error {
	tpl := cfg.WelcomeMessage
	if tpl == "" {
		tpl = guildcfg.DefaultWelcomeMessage
	}
	name, count := m.guildInfo(guildID)
	_, err := m.app.Client.Rest.CreateMessage(cfg.WelcomeChannel, discord.MessageCreate{
		Embeds: []discord.Embed{{
			Description: app.Render(tpl, Vars(user, name, count)),
			Color:       app.ColorSuccess,
			Thumbnail:   &discord.EmbedResource{URL: user.EffectiveAvatarURL()},
		}},
		Content:         user.Mention(),
		AllowedMentions: &discord.AllowedMentions{Users: []snowflake.ID{user.ID}},
	})
	return err
}

func (m *Module) onLeave(e *events.GuildMemberLeave) {
	cfg, err := m.app.Settings.Get(context.Background(), e.GuildID)
	if err != nil {
		return
	}
	m.logLeave(e, cfg)
	if cfg.WelcomeChannel == 0 {
		return
	}
	tpl := cfg.GoodbyeMessage
	if tpl == "" {
		tpl = guildcfg.DefaultGoodbyeMessage
	}
	name, count := m.guildInfo(e.GuildID)
	if _, err := m.app.Client.Rest.CreateMessage(cfg.WelcomeChannel, discord.MessageCreate{
		Embeds:          []discord.Embed{{Description: app.Render(tpl, Vars(e.User, name, count)), Color: app.ColorWarn}},
		AllowedMentions: &discord.AllowedMentions{},
	}); err != nil {
		m.app.Logger.Warn("goodbye message failed", slog.Any("err", err), slog.String("guild", e.GuildID.String()))
	}
}

func (m *Module) guildInfo(guildID snowflake.ID) (string, int) {
	g, ok := m.app.Client.Caches.Guild(guildID)
	if !ok {
		return "the server", 0
	}
	return g.Name, g.MemberCount
}

func (m *Module) welcomeTest(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	cfg, err := m.app.Settings.Get(e.Ctx, *e.GuildID())
	if err != nil {
		return err
	}
	if cfg.WelcomeChannel == 0 {
		return app.Errorf("No welcome channel set. Use `/config welcome` first.")
	}
	if err := m.sendWelcome(*e.GuildID(), cfg, e.User()); err != nil {
		return err
	}
	return e.CreateMessage(app.Success("Sent a test welcome message to %s.", discord.ChannelMention(cfg.WelcomeChannel)))
}

func (m *Module) verifyPanel(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	cfg, err := m.app.Settings.Get(e.Ctx, *e.GuildID())
	if err != nil {
		return err
	}
	if cfg.VerifyRole == 0 {
		return app.Errorf("Set the verified role first with `/config verify`.")
	}
	if err := app.CheckAssignable(e.Client(), *e.GuildID(), cfg.VerifyRole); err != nil {
		return err
	}
	text := strings.TrimSpace(d.String("message"))
	if text == "" {
		text = "Welcome! Please read the rules, then click the button below to get access to the server."
	}
	if _, err := e.Client().Rest.CreateMessage(e.Channel().ID(), discord.MessageCreate{
		Embeds:     []discord.Embed{{Title: "Verification", Description: text, Color: app.ColorInfo}},
		Components: []discord.LayoutComponent{discord.NewActionRow(discord.NewSuccessButton("✅ Verify", "/verify"))},
	}); err != nil {
		return fmt.Errorf("post verify panel: %w", err)
	}
	return e.CreateMessage(app.Success("Verification panel posted."))
}

func (m *Module) verify(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	cfg, err := m.app.Settings.Get(e.Ctx, *e.GuildID())
	if err != nil {
		return err
	}
	if cfg.VerifyRole == 0 {
		return app.Errorf("Verification isn't configured right now. Please contact a moderator.")
	}
	for _, r := range e.Member().RoleIDs {
		if r == cfg.VerifyRole {
			return e.CreateMessage(app.Ephemeral("You're already verified."))
		}
	}
	if err := e.Client().Rest.AddMemberRole(*e.GuildID(), e.User().ID, cfg.VerifyRole, rest.WithReason("Verified via button")); err != nil {
		if app.IsForbidden(err) {
			return app.Errorf("I couldn't give you the role (missing permissions). Please contact a moderator.")
		}
		return err
	}
	return e.CreateMessage(app.Success("You're verified. Welcome!"))
}
