// Package leveling awards XP for chatting, announces level-ups and grants reward roles.
package leveling

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
)

const (
	xpCooldown = time.Minute
	xpMin      = 15
	xpMax      = 25
	pageSize   = 10
)

type Module struct{ app *app.App }

func New(a *app.App) *Module { return &Module{app: a} }

func (m *Module) Name() string { return "leveling" }

func (m *Module) Commands() []discord.ApplicationCommandCreate {
	return []discord.ApplicationCommandCreate{
		discord.SlashCommandCreate{Name: "rank", Description: "Show your (or someone's) level", Contexts: app.GuildOnly,
			Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionUser{Name: "user", Description: "Member"}}},
		discord.SlashCommandCreate{Name: "leaderboard", Description: "Top members by XP", Contexts: app.GuildOnly,
			Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionInt{Name: "page", Description: "Page", MinValue: app.Ptr(1)}}},
		discord.SlashCommandCreate{Name: "xp", Description: "Adjust a member's XP", Contexts: app.GuildOnly,
			DefaultMemberPermissions: app.Perms(discord.PermissionManageGuild),
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionUser{Name: "user", Description: "Member", Required: true},
				discord.ApplicationCommandOptionInt{Name: "amount", Description: "XP to add (negative to remove)", Required: true},
			}},
	}
}

func (m *Module) Register(r handler.Router) {
	r.SlashCommand("/rank", m.rank)
	r.SlashCommand("/leaderboard", m.leaderboard)
	r.ButtonComponent("/leaderboard-page/{page}", m.leaderboardPage)
	r.SlashCommand("/xp", m.adjust)
}

func (m *Module) Listeners() []bot.EventListener {
	return []bot.EventListener{app.AsyncListener(m.app.Logger, m.onMessage), app.AsyncListener(m.app.Logger, m.onJoin)}
}

// onJoin gives members who come back the reward roles of the level they kept.
func (m *Module) onJoin(e *events.GuildMemberJoin) {
	ctx := context.Background()
	cfg, err := m.app.Settings.Get(ctx, e.GuildID)
	// With a verification button, a reward role could let them past it. They get theirs at the next level instead.
	if err != nil || !cfg.LevelingEnabled || len(cfg.LevelRewards) == 0 || cfg.VerifyRole != 0 {
		return
	}
	en, _, err := m.get(ctx, e.GuildID, e.Member.User.ID)
	if err != nil {
		m.app.Logger.Warn("level of a returning member", slog.Any("err", err))
		return
	}
	level, _, _ := LevelFromXP(en.XP)
	m.applyRewards(e.GuildID, e.Member.User.ID, level, cfg.LevelRewards)
}

func (m *Module) onMessage(e *events.GuildMessageCreate) {
	if e.Message.Author.Bot || e.Message.WebhookID != nil || e.Message.Author.System {
		return
	}
	ctx := context.Background()
	cfg, err := m.app.Settings.Get(ctx, e.GuildID)
	if err != nil || !cfg.LevelingEnabled {
		return
	}
	gain := int64(xpMin + rand.IntN(xpMax-xpMin+1))
	newXP, granted, err := m.award(ctx, e.GuildID, e.Message.Author.ID, gain, time.Now())
	if err != nil {
		m.app.Logger.Warn("award xp", slog.Any("err", err))
		return
	}
	if !granted {
		return
	}
	oldLevel, _, _ := LevelFromXP(newXP - gain)
	newLevel, _, _ := LevelFromXP(newXP)
	if newLevel <= oldLevel {
		return
	}
	rewards := m.applyRewards(e.GuildID, e.Message.Author.ID, newLevel, cfg.LevelRewards)
	channel := cfg.LevelUpChannel
	if channel == 0 {
		channel = e.ChannelID
	}
	text := fmt.Sprintf("🎉 %s reached **level %d**!", e.Message.Author.Mention(), newLevel)
	if len(rewards) > 0 {
		text += " Unlocked: " + strings.Join(rewards, ", ")
	}
	_, _ = m.app.Client.Rest.CreateMessage(channel, discord.MessageCreate{
		Content:         text,
		AllowedMentions: &discord.AllowedMentions{Users: []snowflake.ID{e.Message.Author.ID}},
	})
}

// award adds XP if the user is off cooldown. Returns the new total and whether XP was granted.
func (m *Module) award(ctx context.Context, guildID, userID snowflake.ID, gain int64, now time.Time) (int64, bool, error) {
	g, u := int64(guildID), int64(userID)
	// First message ever: insert with XP.
	res, err := m.app.DB.ExecContext(ctx,
		`INSERT INTO member_xp (guild_id, user_id, xp, messages, last_xp_at) VALUES (?, ?, ?, 1, ?)
		 ON CONFLICT (guild_id, user_id) DO NOTHING`, g, u, gain, now.Unix())
	if err != nil {
		return 0, false, err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return gain, true, nil
	}
	// Off cooldown: grant XP.
	var xp int64
	err = m.app.DB.QueryRowContext(ctx,
		`UPDATE member_xp SET xp = xp + ?, messages = messages + 1, last_xp_at = ?
		 WHERE guild_id = ? AND user_id = ? AND last_xp_at <= ? RETURNING xp`,
		gain, now.Unix(), g, u, now.Add(-xpCooldown).Unix()).Scan(&xp)
	if err == nil {
		return xp, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, false, err
	}
	// On cooldown: just count the message.
	_, err = m.app.DB.ExecContext(ctx, `UPDATE member_xp SET messages = messages + 1 WHERE guild_id = ? AND user_id = ?`, g, u)
	return 0, false, err
}

// applyRewards grants every reward role at or below level the member doesn't have yet.
func (m *Module) applyRewards(guildID, userID snowflake.ID, level int, rewards map[int]snowflake.ID) []string {
	member, ok := m.app.Client.Caches.Member(guildID, userID)
	var granted []string
	for lvl, roleID := range rewards {
		if lvl > level || (ok && slices.Contains(member.RoleIDs, roleID)) {
			continue
		}
		if err := m.app.Client.Rest.AddMemberRole(guildID, userID, roleID, rest.WithReason(fmt.Sprintf("Level %d reward", lvl))); err != nil {
			m.app.Logger.Warn("level reward", slog.Any("err", err), slog.String("role", roleID.String()))
			continue
		}
		if lvl == level {
			granted = append(granted, discord.RoleMention(roleID))
		}
	}
	return granted
}

type entry struct {
	UserID   snowflake.ID
	XP       int64
	Messages int64
}

func (m *Module) get(ctx context.Context, guildID, userID snowflake.ID) (entry, int, error) {
	en := entry{UserID: userID}
	err := m.app.DB.QueryRowContext(ctx, `SELECT xp, messages FROM member_xp WHERE guild_id = ? AND user_id = ?`,
		int64(guildID), int64(userID)).Scan(&en.XP, &en.Messages)
	if errors.Is(err, sql.ErrNoRows) {
		return en, 0, nil
	}
	if err != nil {
		return en, 0, err
	}
	var rank int
	err = m.app.DB.QueryRowContext(ctx, `SELECT COUNT(*) + 1 FROM member_xp WHERE guild_id = ? AND xp > ?`, int64(guildID), en.XP).Scan(&rank)
	return en, rank, err
}

func (m *Module) rank(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	user := e.User()
	if u, ok := d.OptUser("user"); ok {
		user = u
	}
	if user.Bot {
		return app.Errorf("Bots don't earn XP.")
	}
	en, pos, err := m.get(e.Ctx, *e.GuildID(), user.ID)
	if err != nil {
		return err
	}
	level, into, needed := LevelFromXP(en.XP)
	const width = 20
	filled := int(float64(width) * float64(into) / float64(needed))
	bar := strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
	rankText := "unranked"
	if pos > 0 {
		rankText = fmt.Sprintf("#%d", pos)
	}
	return e.CreateMessage(discord.MessageCreate{Embeds: []discord.Embed{{
		Author:      &discord.EmbedAuthor{Name: user.EffectiveName(), IconURL: user.EffectiveAvatarURL()},
		Description: fmt.Sprintf("**Level %d** · Rank %s\n`%s` %d / %d XP\nTotal: %d XP · %d messages", level, rankText, bar, into, needed, en.XP, en.Messages),
		Color:       app.ColorInfo,
	}}, Flags: discord.MessageFlagEphemeral})
}

func (m *Module) leaderboard(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	embed, buttons, err := m.leaderboardMessage(e.Ctx, *e.GuildID(), d.Int("page"))
	if err != nil {
		return err
	}
	return e.CreateMessage(discord.MessageCreate{Embeds: []discord.Embed{embed}, Components: buttons,
		AllowedMentions: &discord.AllowedMentions{}, Flags: discord.MessageFlagEphemeral})
}

func (m *Module) leaderboardPage(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	page, _ := strconv.Atoi(e.Vars["page"])
	embed, buttons, err := m.leaderboardMessage(e.Ctx, *e.GuildID(), page)
	if err != nil {
		return err
	}
	return e.UpdateMessage(discord.MessageUpdate{Embeds: &[]discord.Embed{embed}, Components: &buttons})
}

func (m *Module) leaderboardMessage(ctx context.Context, guildID snowflake.ID, page int) (discord.Embed, []discord.LayoutComponent, error) {
	var total int
	if err := m.app.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM member_xp WHERE guild_id = ? AND xp > 0`, int64(guildID)).Scan(&total); err != nil {
		return discord.Embed{}, nil, err
	}
	if total == 0 {
		return discord.Embed{}, nil, app.Errorf("Nobody has earned XP yet. Admins can turn levels on with `/setup` or `/config leveling`.")
	}
	pages := (total + pageSize - 1) / pageSize
	page = min(max(page, 1), pages)
	rows, err := m.app.DB.QueryContext(ctx, `SELECT user_id, xp FROM member_xp WHERE guild_id = ? AND xp > 0 ORDER BY xp DESC, user_id LIMIT ? OFFSET ?`,
		int64(guildID), pageSize, (page-1)*pageSize)
	if err != nil {
		return discord.Embed{}, nil, err
	}
	defer rows.Close()
	var b strings.Builder
	i := (page - 1) * pageSize
	for rows.Next() {
		var uid, xp int64
		if err := rows.Scan(&uid, &xp); err != nil {
			return discord.Embed{}, nil, err
		}
		i++
		level, _, _ := LevelFromXP(xp)
		medal := map[int]string{1: "🥇", 2: "🥈", 3: "🥉"}[i]
		if medal == "" {
			medal = fmt.Sprintf("`#%d`", i)
		}
		fmt.Fprintf(&b, "%s %s · level **%d** · %d XP\n", medal, discord.UserMention(snowflake.ID(uid)), level, xp)
	}
	return discord.Embed{Title: "Leaderboard", Description: b.String(), Color: app.ColorInfo,
		Footer: &discord.EmbedFooter{Text: fmt.Sprintf("Page %d/%d", page, pages)}}, app.Pager("/leaderboard-page", page, pages), rows.Err()
}

func (m *Module) adjust(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	user := d.User("user")
	amount := int64(d.Int("amount"))
	if err := e.DeferCreateMessage(true); err != nil { // there can be many reward roles to change
		return err
	}
	var xp int64
	err := m.app.DB.QueryRowContext(e.Ctx,
		`INSERT INTO member_xp (guild_id, user_id, xp) VALUES (?, ?, MAX(?, 0))
		 ON CONFLICT (guild_id, user_id) DO UPDATE SET xp = MAX(xp + ?, 0) RETURNING xp`,
		int64(*e.GuildID()), int64(user.ID), amount, amount).Scan(&xp)
	if err != nil {
		return err
	}
	cfg, _ := m.app.Settings.Get(e.Ctx, *e.GuildID())
	level, _, _ := LevelFromXP(xp)
	m.applyRewards(*e.GuildID(), user.ID, level, cfg.LevelRewards)
	if member, ok := d.OptMember("user"); ok && amount < 0 {
		earned := map[snowflake.ID]bool{} // one role can be the reward for several levels
		for lvl, role := range cfg.LevelRewards {
			earned[role] = earned[role] || lvl <= level
		}
		for role, ok := range earned {
			if ok || !slices.Contains(member.RoleIDs, role) {
				continue
			}
			if err := m.app.Client.Rest.RemoveMemberRole(*e.GuildID(), user.ID, role, rest.WithReason("Below the reward's level")); err != nil {
				m.app.Logger.Warn("remove level reward", slog.Any("err", err), slog.String("role", role.String()))
			}
		}
	}
	_, err = e.UpdateInteractionResponse(discord.MessageUpdate{
		Embeds: app.Ptr(app.Success("%s now has %d XP (level %d).", user.Mention(), xp, level).Embeds)})
	return err
}
