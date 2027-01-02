// Package moderation implements kick/ban/timeout/warn/purge/lock with a per-guild case log.
package moderation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/omit"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/scheduler"
)

const (
	jobUnban       = "moderation.unban"
	maxTimeout     = 28 * 24 * time.Hour
	purgeMaxPages  = 10                  // of 100 messages, searched for one user's messages
	purgeMaxAge    = 14 * 24 * time.Hour // Discord rejects bulk deletes of older messages
	defaultReason  = "No reason provided"
	warningsToShow = 15
)

type Module struct {
	app   *app.App
	cases *CaseStore
	watch watch
}

func New(a *app.App) *Module {
	return &Module{app: a, cases: &CaseStore{db: a.DB}}
}

func (m *Module) Name() string { return "moderation" }

func userOpt(desc string) discord.ApplicationCommandOption {
	return discord.ApplicationCommandOptionUser{Name: "user", Description: desc, Required: true}
}

func reasonOpt(required bool) discord.ApplicationCommandOption {
	return discord.ApplicationCommandOptionString{Name: "reason", Description: "Reason (shown in the mod log and audit log)", Required: required, MaxLength: app.Ptr(400)}
}

func cmd(name, desc string, perm discord.Permissions, opts ...discord.ApplicationCommandOption) discord.SlashCommandCreate {
	return discord.SlashCommandCreate{
		Name: name, Description: desc, Options: opts,
		Contexts: app.GuildOnly, DefaultMemberPermissions: app.Perms(perm),
	}
}

func sub(name, desc string, opts ...discord.ApplicationCommandOption) discord.ApplicationCommandOption {
	return discord.ApplicationCommandOptionSubCommand{Name: name, Description: desc, Options: opts}
}

func (m *Module) Commands() []discord.ApplicationCommandCreate {
	caseOpt := discord.ApplicationCommandOptionInt{Name: "case", Description: "Case number", Required: true, MinValue: app.Ptr(1)}
	return []discord.ApplicationCommandCreate{
		cmd("warn", "Warn a member", discord.PermissionModerateMembers, userOpt("Member to warn"), reasonOpt(true)),
		cmd("case", "Look up and change warnings and other moderation cases", discord.PermissionModerateMembers,
			sub("history", "List a member's moderation history", userOpt("Member")),
			sub("show", "Show a case", caseOpt),
			sub("reason", "Change the reason of a case", caseOpt, reasonOpt(true)),
			sub("revoke", "Revoke a warning", caseOpt),
			sub("clear", "Revoke all of a member's active warnings", userOpt("Member"))),
		cmd("kick", "Kick a member", discord.PermissionKickMembers, userOpt("Member to kick"), reasonOpt(false)),
		cmd("ban", "Ban a user, optionally temporarily", discord.PermissionBanMembers,
			userOpt("User to ban"), reasonOpt(false),
			discord.ApplicationCommandOptionString{Name: "duration", Description: "Temporary ban length, e.g. 1d, 12h (omit for permanent)"},
			discord.ApplicationCommandOptionInt{Name: "delete_messages", Description: "Delete their recent messages", Choices: []discord.ApplicationCommandOptionChoiceInt{
				{Name: "Don't delete", Value: 0}, {Name: "Last hour", Value: 3600}, {Name: "Last 24 hours", Value: 86400}, {Name: "Last 7 days", Value: 604800},
			}},
		),
		cmd("unban", "Unban a user", discord.PermissionBanMembers,
			discord.ApplicationCommandOptionString{Name: "user_id", Description: "ID of the banned user", Required: true}, reasonOpt(false)),
		cmd("timeout", "Time out a member", discord.PermissionModerateMembers,
			userOpt("Member to time out"),
			discord.ApplicationCommandOptionString{Name: "duration", Description: "Length, e.g. 10m, 2h, 1d (max 28d)", Required: true},
			reasonOpt(false)),
		cmd("untimeout", "Remove a member's timeout", discord.PermissionModerateMembers, userOpt("Member"), reasonOpt(false)),
		cmd("purge", "Bulk delete recent messages, except pinned ones", discord.PermissionManageMessages,
			discord.ApplicationCommandOptionInt{Name: "amount", Description: "How many to delete (1-100)", Required: true, MinValue: app.Ptr(1), MaxValue: app.Ptr(100)},
			discord.ApplicationCommandOptionUser{Name: "user", Description: "Only delete this user's messages (looks back up to 1,000)"}),
		cmd("slowmode", "Set channel slowmode", discord.PermissionManageChannels,
			discord.ApplicationCommandOptionString{Name: "interval", Description: "e.g. 5s, 1m, 2h, or 'off'", Required: true}),
		cmd("lock", "Prevent @everyone from sending messages here", discord.PermissionManageChannels, reasonOpt(false)),
		cmd("unlock", "Undo /lock", discord.PermissionManageChannels, reasonOpt(false)),
	}
}

func (m *Module) Register(r handler.Router) {
	r.SlashCommand("/warn", m.warn)
	r.Route("/case", func(r handler.Router) {
		r.SlashCommand("/history", m.history)
		r.SlashCommand("/show", m.showCase)
		r.SlashCommand("/reason", m.setReason)
		r.SlashCommand("/revoke", m.unwarn)
		r.SlashCommand("/clear", m.clearWarnings)
	})
	r.SlashCommand("/kick", m.kick)
	r.SlashCommand("/ban", m.ban)
	r.SlashCommand("/unban", m.unban)
	r.SlashCommand("/timeout", m.timeout)
	r.SlashCommand("/untimeout", m.untimeout)
	r.SlashCommand("/purge", m.purge)
	r.SlashCommand("/slowmode", m.slowmode)
	r.SlashCommand("/lock", m.lock(true))
	r.SlashCommand("/unlock", m.lock(false))
}

func (m *Module) Jobs() map[string]scheduler.HandlerFunc {
	return map[string]scheduler.HandlerFunc{jobUnban: m.runUnban}
}

// Listeners: a temporary ban lifted by hand in Discord is over. Its timer must not end a later ban made there.
func (m *Module) Listeners() []bot.EventListener {
	return []bot.EventListener{
		app.AsyncListener(m.app.Logger, func(e *events.GuildUnban) {
			if _, err := m.app.Scheduler.CancelKey(context.Background(), unbanKey(e.GuildID, e.User.ID)); err != nil {
				m.app.Logger.Error("cancel unban", slog.Any("err", err), slog.String("guild", e.GuildID.String()))
			}
		}),
		app.AsyncListener(m.app.Logger, func(e *events.GuildMessageCreate) { m.automod(e.GenericGuildMessage, false) }),
		app.AsyncListener(m.app.Logger, m.onEdited),
	}
}

// ---- helpers ----

func reason(d discord.SlashCommandInteractionData) string {
	if r, ok := d.OptString("reason"); ok && strings.TrimSpace(r) != "" {
		return strings.TrimSpace(r)
	}
	return defaultReason
}

// targetMember resolves the "user" option as a guild member, erroring if they aren't one.
func targetMember(d discord.SlashCommandInteractionData) (discord.ResolvedMember, error) {
	member, ok := d.OptMember("user")
	if !ok {
		return member, app.Errorf("That user isn't a member of this server.")
	}
	return member, nil
}

func unbanKey(guildID, userID snowflake.ID) string {
	return fmt.Sprintf("unban:%d:%d", guildID, userID)
}

// record stores a case and posts it to the mod log.
func (m *Module) record(ctx context.Context, c *Case) error {
	if err := m.cases.Create(ctx, c); err != nil {
		return fmt.Errorf("store case: %w", err)
	}
	m.postModLog(ctx, c)
	return nil
}

func (m *Module) postModLog(ctx context.Context, c *Case) { m.modLog(ctx, c.GuildID, caseEmbed(c)) }

func (m *Module) modLog(ctx context.Context, guildID snowflake.ID, embed discord.Embed) {
	postLog(ctx, m.app, guildID, embed)
}

var actionColors = map[Action]int{
	ActionWarn: app.ColorWarn, ActionKick: 0xE67E22, ActionBan: app.ColorError, ActionTempBan: app.ColorError,
	ActionTimeout: 0xE67E22, ActionUnban: app.ColorSuccess, ActionUntimeout: app.ColorSuccess,
	ActionUnlock: app.ColorSuccess, ActionLock: app.ColorWarn, ActionPurge: app.ColorInfo,
}

func caseEmbed(c *Case) discord.Embed {
	title := fmt.Sprintf("Case #%d · %s", c.CaseNo, strings.ToUpper(string(c.Action)))
	if c.Action == ActionWarn && !c.Active {
		title += " (no longer counts)"
	}
	target := discord.UserMention(c.TargetID) + fmt.Sprintf(" (`%d`)", c.TargetID)
	if c.OnChannel() {
		target = discord.ChannelMention(c.TargetID)
	}
	fields := []discord.EmbedField{
		{Name: "Target", Value: target, Inline: app.Ptr(true)},
		{Name: "Moderator", Value: discord.UserMention(c.ModeratorID), Inline: app.Ptr(true)},
	}
	if c.Duration > 0 {
		fields = append(fields, discord.EmbedField{Name: "Duration", Value: app.FormatDuration(c.Duration), Inline: app.Ptr(true)})
	}
	fields = append(fields, discord.EmbedField{Name: "Reason", Value: c.Reason})
	return discord.Embed{Title: title, Color: actionColors[c.Action], Fields: fields, Timestamp: &c.CreatedAt}
}

// notify DMs the target about an action. Best effort: users may have DMs closed. A kick or ban is announced before it
// happens, because the bot can't reach them afterwards, so takeBack deletes the message if it then fails.
func (m *Module) notify(userID snowflake.ID, guildID snowflake.ID, text string) (takeBack func()) {
	guildName := "a server"
	if g, ok := m.app.Client.Caches.Guild(guildID); ok {
		guildName = "**" + g.Name + "**"
	}
	ch, err := m.app.Client.Rest.CreateDMChannel(userID)
	if err != nil {
		return func() {}
	}
	msg, err := m.app.Client.Rest.CreateMessage(ch.ID(), discord.MessageCreate{Content: fmt.Sprintf("You have been %s in %s.", text, guildName)})
	return func() {
		if err == nil {
			_ = m.app.Client.Rest.DeleteMessage(ch.ID(), msg.ID)
		}
	}
}

// respondCase confirms an action to the moderator only; the public record is the mod log. The answer must have been
// deferred: the DM, the action and the mod log take several requests, and Discord only waits 3 seconds.
func (m *Module) respondCase(e *handler.CommandEvent, c *Case, summary string) error {
	_, err := e.UpdateInteractionResponse(discord.MessageUpdate{
		Content:         &summary,
		Embeds:          &[]discord.Embed{caseEmbed(c)},
		AllowedMentions: &discord.AllowedMentions{},
	})
	return err
}

// recordDone records and confirms something that has already happened in Discord. So if it can't be saved, because the
// disk is full, say, it must not look as if it failed.
func (m *Module) recordDone(e *handler.CommandEvent, c *Case, summary string) error {
	err := m.record(e.Ctx, c)
	if err == nil {
		return m.respondCase(e, c, summary)
	}
	m.app.Logger.Error("save case", slog.Any("err", err), slog.String("guild", c.GuildID.String()), slog.String("action", string(c.Action)))
	summary += "\n⚠️ I couldn't save this as a case, so it's missing from their history and the mod log."
	_, err = e.UpdateInteractionResponse(discord.MessageUpdate{Content: &summary, AllowedMentions: &discord.AllowedMentions{}})
	return err
}

// done confirms a change to the moderator only. The answer must have been deferred.
func done(e *handler.CommandEvent, format string, args ...any) error {
	_, err := e.UpdateInteractionResponse(discord.MessageUpdate{Embeds: app.Ptr(app.Success(format, args...).Embeds)})
	return err
}

// botNeeds is checked before telling someone about a kick or ban, or they'd hear of one that then fails.
func botNeeds(has *discord.Permissions, perm discord.Permissions) error {
	if has != nil && !has.Has(perm) {
		return app.Errorf("I need the **%s** permission for that.", perm)
	}
	return nil
}

// ---- warnings ----

func (m *Module) warn(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	guildID := *e.GuildID()
	target, err := targetMember(d)
	if err != nil {
		return err
	}
	if target.User.Bot {
		return app.Errorf("Bots can't be warned.")
	}
	if err := checkHierarchy(e.Client(), guildID, e.Member().Member, &target.Member); err != nil {
		return err
	}
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	c := &Case{GuildID: guildID, Action: ActionWarn, TargetID: target.User.ID, ModeratorID: e.User().ID, Reason: reason(d)}
	count, err := m.giveWarning(e.Ctx, c)
	if err != nil {
		return err
	}
	summary := fmt.Sprintf("⚠️ Warned %s (%d active warning%s).", target.User.Mention(), count, app.Plural(count))
	did, err := m.escalate(e.Ctx, guildID, e.AppPermissions(), target.Member, count)
	if err != nil {
		did = err.Error()
	}
	if did != "" {
		summary += "\n" + did
	}
	return m.respondCase(e, c, summary)
}

// giveWarning records a warning, tells its target, and returns how many they have now.
func (m *Module) giveWarning(ctx context.Context, c *Case) (int, error) {
	if err := m.record(ctx, c); err != nil {
		return 0, err
	}
	m.notify(c.TargetID, c.GuildID, "warned: "+c.Reason)
	return m.cases.ActiveWarnings(ctx, c.GuildID, c.TargetID)
}

// escalate applies configured automatic punishments and describes what it did, or why that failed. perms are the
// bot's own.
func (m *Module) escalate(ctx context.Context, guildID snowflake.ID, perms *discord.Permissions, target discord.Member, warnings int) (string, error) {
	cfg, err := m.app.Settings.Get(ctx, guildID)
	if err != nil {
		return "", err
	}
	selfID := m.app.Client.ID()
	autoReason := fmt.Sprintf("Automatic: reached %d warnings", warnings)
	switch {
	case cfg.WarnBanAt > 0 && warnings >= cfg.WarnBanAt:
		if err := botNeeds(perms, discord.PermissionBanMembers); err != nil {
			return "", app.Errorf("Escalation ban failed: %s", err)
		}
		takeBack := m.notify(target.User.ID, guildID, "banned: "+autoReason)
		if err := m.app.Client.Rest.AddBan(guildID, target.User.ID, 0, rest.WithReason(autoReason)); err != nil {
			takeBack()
			return "", app.Errorf("Escalation ban failed: %s", app.Explain(err).Message)
		}
		// This ban is permanent: an older temporary ban must not end it.
		_, _ = m.app.Scheduler.CancelKey(ctx, unbanKey(guildID, target.User.ID))
		_ = m.record(ctx, &Case{GuildID: guildID, Action: ActionBan, TargetID: target.User.ID, ModeratorID: selfID, Reason: autoReason})
		return "🔨 Escalated: banned.", nil
	case cfg.WarnTimeoutAt > 0 && warnings >= cfg.WarnTimeoutAt:
		d := time.Duration(max(cfg.WarnTimeoutMinutes, 1)) * time.Minute
		until := time.Now().Add(d)
		if now := target.CommunicationDisabledUntil; now != nil && now.After(until) {
			return "🔇 Already timed out until " + app.Timestamp(*now, "f") + ", which is longer than the automatic timeout.", nil
		}
		if _, err := m.app.Client.Rest.UpdateMember(guildID, target.User.ID,
			discord.MemberUpdate{CommunicationDisabledUntil: omit.New(&until)}, rest.WithReason(autoReason)); err != nil {
			return "", app.Errorf("Escalation timeout failed: %s", app.Explain(err).Message)
		}
		m.notify(target.User.ID, guildID, "timed out for "+app.FormatDuration(d)+": "+autoReason)
		_ = m.record(ctx, &Case{GuildID: guildID, Action: ActionTimeout, TargetID: target.User.ID, ModeratorID: selfID, Reason: autoReason, Duration: d})
		return fmt.Sprintf("🔇 Escalated: timed out for %s.", app.FormatDuration(d)), nil
	}
	return "", nil
}

func (m *Module) history(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	user := d.User("user")
	cases, err := m.cases.ForTarget(e.Ctx, *e.GuildID(), user.ID, warningsToShow)
	if err != nil {
		return err
	}
	if len(cases) == 0 {
		return e.CreateMessage(app.Ephemeral("%s has a clean record.", user.Mention()))
	}
	active, _ := m.cases.ActiveWarnings(e.Ctx, *e.GuildID(), user.ID)
	var b strings.Builder
	for _, c := range cases {
		mark := ""
		if c.Action == ActionWarn && !c.Active {
			mark = " · no longer counts"
		}
		fmt.Fprintf(&b, "**#%d** `%s`%s · %s · %s\n", c.CaseNo, c.Action, mark, app.Timestamp(c.CreatedAt, "R"), app.Truncate(c.Reason, 80))
	}
	return e.CreateMessage(discord.MessageCreate{
		Embeds: []discord.Embed{{
			Title:       "History for " + user.EffectiveName(),
			Description: b.String(),
			Color:       app.ColorInfo,
			Footer:      &discord.EmbedFooter{Text: fmt.Sprintf("%d active warning%s · showing latest %d", active, app.Plural(active), len(cases))},
		}},
		Flags: discord.MessageFlagEphemeral,
	})
}

func (m *Module) unwarn(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	c, err := RevokeWarning(e.Ctx, m.app, *e.GuildID(), d.Int("case"), e.User().ID)
	if err != nil {
		return err
	}
	return done(e, "Revoked warning #%d for %s.", c.CaseNo, discord.UserMention(c.TargetID))
}

func (m *Module) clearWarnings(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	user := d.User("user")
	n, err := ClearWarnings(e.Ctx, m.app, *e.GuildID(), user.ID, e.User().ID)
	if err != nil {
		return err
	}
	return done(e, "Revoked %d warning%s for %s.", n, app.Plural(int(n)), user.Mention())
}

func (m *Module) showCase(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	c, err := m.cases.Get(e.Ctx, *e.GuildID(), d.Int("case"))
	if err != nil {
		return err
	}
	if c == nil {
		return app.Errorf("Case #%d not found.", d.Int("case"))
	}
	return e.CreateMessage(discord.MessageCreate{Embeds: []discord.Embed{caseEmbed(c)}, Flags: discord.MessageFlagEphemeral})
}

func (m *Module) setReason(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	if err := ChangeReason(e.Ctx, m.app, *e.GuildID(), d.Int("case"), reason(d), e.User().ID); err != nil {
		return err
	}
	return done(e, "Updated the reason for case #%d.", d.Int("case"))
}

// ---- kick / ban ----

func (m *Module) kick(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	guildID := *e.GuildID()
	target, err := targetMember(d)
	if err != nil {
		return err
	}
	if err := checkHierarchy(e.Client(), guildID, e.Member().Member, &target.Member); err != nil {
		return err
	}
	if err := botNeeds(e.AppPermissions(), discord.PermissionKickMembers); err != nil {
		return err
	}
	r := reason(d)
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	takeBack := m.notify(target.User.ID, guildID, "kicked: "+r)
	if err := e.Client().Rest.RemoveMember(guildID, target.User.ID, rest.WithReason(r)); err != nil {
		takeBack()
		return fmt.Errorf("kick: %w", err)
	}
	c := &Case{GuildID: guildID, Action: ActionKick, TargetID: target.User.ID, ModeratorID: e.User().ID, Reason: r}
	return m.recordDone(e, c, fmt.Sprintf("👢 Kicked %s.", target.User.Mention()))
}

func (m *Module) ban(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	guildID := *e.GuildID()
	user := d.User("user")
	var member *discord.Member
	if rm, ok := d.OptMember("user"); ok {
		member = &rm.Member
	}
	if err := checkHierarchy(e.Client(), guildID, e.Member().Member, member); err != nil {
		return err
	}
	if err := botNeeds(e.AppPermissions(), discord.PermissionBanMembers); err != nil {
		return err
	}

	var dur time.Duration
	if s, ok := d.OptString("duration"); ok {
		var err error
		if dur, err = app.ParseDuration(s); err != nil {
			return app.Errorf("Invalid duration: %v", err)
		}
	}
	r := reason(d)
	action, verb := ActionBan, "banned"
	if dur > 0 {
		action, verb = ActionTempBan, "banned for "+app.FormatDuration(dur)
	}
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	takeBack := func() {}
	if member != nil {
		takeBack = m.notify(user.ID, guildID, verb+": "+r)
	}
	deleteFor := time.Duration(d.Int("delete_messages")) * time.Second
	if err := e.Client().Rest.AddBan(guildID, user.ID, deleteFor, rest.WithReason(r)); err != nil {
		takeBack()
		return fmt.Errorf("ban: %w", err)
	}
	summary := fmt.Sprintf("🔨 %s %s.", capitalize(verb), user.Mention())
	if dur > 0 {
		if _, err := m.app.Scheduler.Schedule(e.Ctx, jobUnban, time.Now().Add(dur),
			unbanPayload{GuildID: guildID, UserID: user.ID},
			scheduler.ScheduleOpts{GuildID: guildID, Key: unbanKey(guildID, user.ID)}); err != nil {
			m.app.Logger.Error("schedule unban", slog.Any("err", err), slog.String("guild", guildID.String()), slog.String("user", user.ID.String()))
			summary += "\n⚠️ I couldn't save when this ban ends, so I won't lift it. Use `/unban` when it's over."
		}
	} else {
		// A permanent ban overrides any pending temp-ban expiry.
		_, _ = m.app.Scheduler.CancelKey(e.Ctx, unbanKey(guildID, user.ID))
	}
	c := &Case{GuildID: guildID, Action: action, TargetID: user.ID, ModeratorID: e.User().ID, Reason: r, Duration: dur}
	return m.recordDone(e, c, summary)
}

type unbanPayload struct {
	GuildID snowflake.ID `json:"guild_id"`
	UserID  snowflake.ID `json:"user_id"`
}

func (m *Module) runUnban(ctx context.Context, job scheduler.Job) error {
	var p unbanPayload
	if err := job.Decode(&p); err != nil {
		return nil // malformed: don't retry
	}
	if last, err := m.cases.LastBan(ctx, p.GuildID, p.UserID); err != nil {
		return err
	} else if last == ActionBan || last == ActionUnban {
		return nil // this temporary ban is over: they were banned for good or unbanned since
	}
	r := "Temporary ban expired"
	if err := m.app.Client.Rest.DeleteBan(p.GuildID, p.UserID, rest.WithReason(r), rest.WithCtx(ctx)); err != nil {
		if isNotFound(err) {
			return nil // already unbanned manually
		}
		if app.IsForbidden(err) && job.Attempts == 0 {
			m.modLog(ctx, p.GuildID, discord.Embed{Title: "Temporary ban not lifted", Color: app.ColorWarn,
				Description: fmt.Sprintf("The ban of %s (`%d`) is over, but I don't have permission to lift it. Give me **Ban Members**, or unban them yourself. "+
					"I'll keep trying for a few hours, and again when I restart.", discord.UserMention(p.UserID), p.UserID)})
		}
		return err
	}
	return m.record(ctx, &Case{GuildID: p.GuildID, Action: ActionUnban, TargetID: p.UserID, ModeratorID: m.app.Client.ID(), Reason: r})
}

func (m *Module) unban(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	guildID := *e.GuildID()
	userID, err := snowflake.Parse(strings.TrimSpace(d.String("user_id")))
	if err != nil {
		return app.Errorf("That isn't a valid user ID.")
	}
	r := reason(d)
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	if err := e.Client().Rest.DeleteBan(guildID, userID, rest.WithReason(r)); err != nil {
		if isNotFound(err) {
			return app.Errorf("That user isn't banned.")
		}
		return fmt.Errorf("unban: %w", err)
	}
	_, _ = m.app.Scheduler.CancelKey(e.Ctx, unbanKey(guildID, userID))
	c := &Case{GuildID: guildID, Action: ActionUnban, TargetID: userID, ModeratorID: e.User().ID, Reason: r}
	return m.recordDone(e, c, fmt.Sprintf("✅ Unbanned %s.", discord.UserMention(userID)))
}

// ---- timeouts ----

func (m *Module) timeout(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	guildID := *e.GuildID()
	target, err := targetMember(d)
	if err != nil {
		return err
	}
	if err := checkHierarchy(e.Client(), guildID, e.Member().Member, &target.Member); err != nil {
		return err
	}
	if target.Permissions.Has(discord.PermissionAdministrator) {
		return app.Errorf("Administrators can't be timed out.")
	}
	dur, err := app.ParseDuration(d.String("duration"))
	if err != nil {
		return app.Errorf("Invalid duration: %v", err)
	}
	if dur > maxTimeout {
		return app.Errorf("Timeouts can be at most 28 days.")
	}
	r := reason(d)
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	until := time.Now().Add(dur)
	if _, err := e.Client().Rest.UpdateMember(guildID, target.User.ID,
		discord.MemberUpdate{CommunicationDisabledUntil: omit.New(&until)}, rest.WithReason(r)); err != nil {
		return fmt.Errorf("timeout: %w", err)
	}
	m.notify(target.User.ID, guildID, "timed out for "+app.FormatDuration(dur)+": "+r)
	c := &Case{GuildID: guildID, Action: ActionTimeout, TargetID: target.User.ID, ModeratorID: e.User().ID, Reason: r, Duration: dur}
	return m.recordDone(e, c, fmt.Sprintf("🔇 Timed out %s until %s.", target.User.Mention(), app.Timestamp(until, "f")))
}

func (m *Module) untimeout(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	guildID := *e.GuildID()
	target, err := targetMember(d)
	if err != nil {
		return err
	}
	if target.CommunicationDisabledUntil == nil || target.CommunicationDisabledUntil.Before(time.Now()) {
		return app.Errorf("%s isn't timed out.", target.User.Mention())
	}
	r := reason(d)
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	if _, err := e.Client().Rest.UpdateMember(guildID, target.User.ID,
		discord.MemberUpdate{CommunicationDisabledUntil: omit.NewNilPtr[time.Time]()}, rest.WithReason(r)); err != nil {
		return fmt.Errorf("untimeout: %w", err)
	}
	c := &Case{GuildID: guildID, Action: ActionUntimeout, TargetID: target.User.ID, ModeratorID: e.User().ID, Reason: r}
	return m.recordDone(e, c, fmt.Sprintf("🔊 Removed timeout for %s.", target.User.Mention()))
}

// ---- channel tools ----

func (m *Module) purge(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	channelID := e.Channel().ID()
	amount := d.Int("amount")
	filterUser, byUser := d.OptUser("user")
	cutoff := time.Now().Add(-purgeMaxAge + time.Minute)
	pages, pageSize := 1, amount
	if byUser { // look further back, until there are enough of theirs
		pages, pageSize = purgeMaxPages, 100
	}
	var (
		ids        []snowflake.ID
		skippedOld int
		pinned     int
		before     snowflake.ID
		err        error
	)
	for range pages {
		msgs, err := e.Client().Rest.GetMessages(channelID, 0, before, 0, pageSize)
		if err != nil {
			return fmt.Errorf("fetch messages: %w", err)
		}
		for _, msg := range msgs {
			before = msg.ID
			if len(ids) == amount || byUser && msg.Author.ID != filterUser.ID {
				continue
			}
			if msg.Pinned { // somebody wanted to keep it, and deleting can't be undone
				pinned++
				continue
			}
			if msg.ID.Time().Before(cutoff) {
				skippedOld++
				continue
			}
			ids = append(ids, msg.ID)
		}
		if len(ids) == amount || len(msgs) < pageSize || before.Time().Before(cutoff) {
			break
		}
	}
	if err := m.deleteMessages(channelID, ids); err != nil {
		return fmt.Errorf("delete messages: %w", err)
	}
	summary := fmt.Sprintf("🧹 Deleted %d message%s.", len(ids), app.Plural(len(ids)))
	if skippedOld > 0 {
		summary += fmt.Sprintf(" Skipped %d older than 14 days.", skippedOld)
	}
	if pinned > 0 {
		summary += fmt.Sprintf(" Kept %d pinned.", pinned)
	}
	if len(ids) > 0 {
		r := fmt.Sprintf("Purged %d message(s)", len(ids))
		if byUser {
			r += " from " + filterUser.Username // the dashboard shows reasons as plain text
		}
		_ = m.record(e.Ctx, &Case{GuildID: *e.GuildID(), Action: ActionPurge, TargetID: channelID, ModeratorID: e.User().ID, Reason: r})
	}
	_, err = e.UpdateInteractionResponse(discord.MessageUpdate{Content: &summary})
	return err
}

func (m *Module) deleteMessages(channelID snowflake.ID, ids []snowflake.ID, opts ...rest.RequestOpt) error {
	switch len(ids) {
	case 0:
		return nil
	case 1: // too few for a bulk delete
		return m.app.Client.Rest.DeleteMessage(channelID, ids[0], opts...)
	default:
		return m.app.Client.Rest.BulkDeleteMessages(channelID, ids, opts...)
	}
}

func (m *Module) slowmode(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	raw := strings.ToLower(strings.TrimSpace(d.String("interval")))
	seconds := 0
	if raw != "off" && raw != "0" {
		dur, err := app.ParseDuration(raw)
		if err != nil {
			return app.Errorf("Invalid interval: %v", err)
		}
		if dur > 6*time.Hour {
			return app.Errorf("Slowmode can be at most 6 hours.")
		}
		seconds = int(dur.Seconds())
	}
	channelID := e.Channel().ID()
	if _, err := e.Client().Rest.UpdateChannel(channelID, discord.GuildTextChannelUpdate{RateLimitPerUser: &seconds}); err != nil {
		return fmt.Errorf("set slowmode: %w", err)
	}
	if seconds == 0 {
		return e.CreateMessage(app.Success("Slowmode disabled."))
	}
	return e.CreateMessage(app.Success("Slowmode set to %s.", app.FormatDuration(time.Duration(seconds)*time.Second)))
}

func (m *Module) lock(locked bool) handler.SlashCommandHandler {
	return func(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
		guildID := *e.GuildID()
		channelID := e.Channel().ID()
		ch, ok := e.Client().Caches.Channel(channelID)
		if !ok {
			return app.Errorf("I can't see this channel's permissions.")
		}
		if _, ok := ch.(discord.GuildThread); ok {
			return app.Errorf("Threads can't be locked on their own. Use this in the channel itself.")
		}
		// @everyone's role ID equals the guild ID. Preserve its other overwrites.
		ow, _ := ch.PermissionOverwrites().Role(guildID)
		allow, deny := ow.Allow, ow.Deny
		send := discord.PermissionSendMessages | discord.PermissionSendMessagesInThreads | discord.PermissionCreatePublicThreads
		var oldAllow, oldDeny int64
		err := m.app.DB.QueryRowContext(e.Ctx, `SELECT allow, deny FROM channel_locks WHERE channel_id = ?`, int64(channelID)).Scan(&oldAllow, &oldDeny)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		switch {
		case locked && deny.Has(send):
			return app.Errorf("Members already can't send messages here.")
		case locked:
			if _, err := m.app.DB.ExecContext(e.Ctx, `INSERT OR REPLACE INTO channel_locks (channel_id, allow, deny) VALUES (?, ?, ?)`,
				int64(channelID), int64(allow&send), int64(deny&send)); err != nil {
				return err
			}
			allow, deny = allow.Remove(send), deny.Add(send)
		case deny&send == 0:
			return app.Errorf("This channel isn't locked.")
		case err == nil:
			allow, deny = allow.Remove(send).Add(discord.Permissions(oldAllow)), deny.Remove(send).Add(discord.Permissions(oldDeny))
		default: // locked by hand, or before locks were remembered
			deny = deny.Remove(send)
		}
		r := reason(d)
		if err := e.DeferCreateMessage(false); err != nil {
			return err
		}
		if err := e.Client().Rest.UpdatePermissionOverwrite(channelID, guildID,
			discord.RolePermissionOverwriteUpdate{Allow: &allow, Deny: &deny}, rest.WithReason(r)); err != nil {
			return fmt.Errorf("update overwrite: %w", err)
		}
		if !locked {
			if _, err := m.app.DB.ExecContext(e.Ctx, `DELETE FROM channel_locks WHERE channel_id = ?`, int64(channelID)); err != nil {
				// The channel is open already, and the next lock replaces what's left here.
				m.app.Logger.Error("forget channel lock", slog.Any("err", err), slog.String("channel", channelID.String()))
			}
		}
		action, text := ActionUnlock, "🔓 Channel unlocked."
		if locked {
			action, text = ActionLock, "🔒 Channel locked."
		}
		_ = m.record(e.Ctx, &Case{GuildID: guildID, Action: action, TargetID: channelID, ModeratorID: e.User().ID, Reason: r})
		text += " " + r
		_, err = e.UpdateInteractionResponse(discord.MessageUpdate{Content: &text, AllowedMentions: &discord.AllowedMentions{}})
		return err
	}
}

// ---- small utils ----

var isNotFound = app.IsNotFound

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
