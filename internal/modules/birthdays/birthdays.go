// Package birthdays stores member birthdays and announces them daily.
package birthdays

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/amjadw/discord-bot/internal/app"
	"github.com/amjadw/discord-bot/internal/scheduler"
)

const (
	jobDaily   = "birthdays.daily"
	jobUnrole  = "birthdays.unrole"
	dailyKey   = "birthdays:daily"
	announceAt = 9 // hour of day (UTC) for announcements
)

type Module struct{ app *app.App }

func New(a *app.App) *Module { return &Module{app: a} }

func (m *Module) Name() string { return "birthdays" }

func (m *Module) Commands() []discord.ApplicationCommandCreate {
	return []discord.ApplicationCommandCreate{
		discord.SlashCommandCreate{
			Name: "birthday", Description: "Birthday announcements", Contexts: app.GuildOnly,
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionSubCommand{Name: "set", Description: "Set your birthday",
					Options: []discord.ApplicationCommandOption{
						discord.ApplicationCommandOptionInt{Name: "month", Description: "Month (1-12)", Required: true, MinValue: app.Ptr(1), MaxValue: app.Ptr(12)},
						discord.ApplicationCommandOptionInt{Name: "day", Description: "Day (1-31)", Required: true, MinValue: app.Ptr(1), MaxValue: app.Ptr(31)},
					}},
				discord.ApplicationCommandOptionSubCommand{Name: "remove", Description: "Remove your birthday"},
				discord.ApplicationCommandOptionSubCommand{Name: "upcoming", Description: "Upcoming birthdays"},
			},
		},
	}
}

func (m *Module) Register(r handler.Router) {
	r.Route("/birthday", func(r handler.Router) {
		r.SlashCommand("/set", m.set)
		r.SlashCommand("/remove", m.remove)
		r.SlashCommand("/upcoming", m.upcoming)
	})
}

func (m *Module) Jobs() map[string]scheduler.HandlerFunc {
	return map[string]scheduler.HandlerFunc{jobDaily: m.runDaily, jobUnrole: m.runUnrole}
}

// Start makes sure the daily job exists (a missed run executes on startup).
func (m *Module) Start() error {
	ctx := context.Background()
	pending, err := m.app.Scheduler.Pending(ctx, 0, jobDaily, dailyKey)
	if err != nil {
		return err
	}
	if len(pending) > 0 {
		return nil
	}
	_, err = m.app.Scheduler.Schedule(ctx, jobDaily, NextAnnouncement(time.Now()), nil, scheduler.ScheduleOpts{Key: dailyKey})
	return err
}

// NextAnnouncement returns the next announcement time strictly after now.
func NextAnnouncement(now time.Time) time.Time {
	now = now.UTC()
	t := time.Date(now.Year(), now.Month(), now.Day(), announceAt, 0, 0, 0, time.UTC)
	if !t.After(now) {
		t = t.AddDate(0, 0, 1)
	}
	return t
}

// ValidDate reports whether month/day exists (Feb 29 allowed).
func ValidDate(month, day int) bool {
	t := time.Date(2024, time.Month(month), day, 0, 0, 0, 0, time.UTC) // 2024 is a leap year
	return int(t.Month()) == month && t.Day() == day
}

func (m *Module) set(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	month, day := d.Int("month"), d.Int("day")
	if !ValidDate(month, day) {
		return app.Errorf("That date doesn't exist.")
	}
	if _, err := m.app.DB.ExecContext(e.Ctx,
		`INSERT INTO birthdays (guild_id, user_id, month, day) VALUES (?, ?, ?, ?)
		 ON CONFLICT (guild_id, user_id) DO UPDATE SET month = excluded.month, day = excluded.day`,
		int64(*e.GuildID()), int64(e.User().ID), month, day); err != nil {
		return err
	}
	return e.CreateMessage(app.Success("Birthday set to **%s %d**. 🎂", time.Month(month), day))
}

func (m *Module) remove(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if _, err := m.app.DB.ExecContext(e.Ctx, `DELETE FROM birthdays WHERE guild_id = ? AND user_id = ?`, int64(*e.GuildID()), int64(e.User().ID)); err != nil {
		return err
	}
	return e.CreateMessage(app.Success("Birthday removed."))
}

func (m *Module) upcoming(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	rows, err := m.app.DB.QueryContext(e.Ctx, `SELECT user_id, month, day FROM birthdays WHERE guild_id = ?`, int64(*e.GuildID()))
	if err != nil {
		return err
	}
	defer rows.Close()
	type bd struct {
		user snowflake.ID
		next time.Time
	}
	now := time.Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	var list []bd
	for rows.Next() {
		var uid int64
		var month, day int
		if err := rows.Scan(&uid, &month, &day); err != nil {
			return err
		}
		list = append(list, bd{snowflake.ID(uid), nextOccurrence(today, month, day)})
	}
	if len(list) == 0 {
		return e.CreateMessage(app.Ephemeral("No birthdays saved yet. Add yours with `/birthday set`."))
	}
	for i := 1; i < len(list); i++ { // small n: insertion sort by next date
		for j := i; j > 0 && list[j].next.Before(list[j-1].next); j-- {
			list[j], list[j-1] = list[j-1], list[j]
		}
	}
	var b strings.Builder
	for i, x := range list {
		if i == 15 {
			break
		}
		when := x.next.Format("Jan 2")
		if x.next.Equal(today) {
			when = "**today** 🎉"
		}
		fmt.Fprintf(&b, "%s · %s\n", when, discord.UserMention(x.user))
	}
	return e.CreateMessage(discord.MessageCreate{
		Embeds:          []discord.Embed{{Title: "🎂 Upcoming birthdays", Description: b.String(), Color: app.ColorInfo}},
		AllowedMentions: &discord.AllowedMentions{},
	})
}

// nextOccurrence finds the next month/day on or after today (Feb 29 falls back to Feb 28 in non-leap years).
func nextOccurrence(today time.Time, month, day int) time.Time {
	for y := today.Year(); ; y++ {
		d := day
		if month == 2 && day == 29 && !isLeap(y) {
			d = 28
		}
		t := time.Date(y, time.Month(month), d, 0, 0, 0, 0, time.UTC)
		if !t.Before(today) {
			return t
		}
	}
}

func isLeap(y int) bool { return y%4 == 0 && (y%100 != 0 || y%400 == 0) }

func (m *Module) runDaily(ctx context.Context, _ scheduler.Job) error {
	now := time.Now().UTC()
	// Reschedule first so a failure below doesn't stop future announcements.
	if _, err := m.app.Scheduler.Schedule(ctx, jobDaily, NextAnnouncement(now), nil, scheduler.ScheduleOpts{Key: dailyKey}); err != nil {
		return err
	}
	query := `SELECT guild_id, user_id FROM birthdays WHERE month = ? AND day = ?`
	args := []any{int(now.Month()), now.Day()}
	if now.Month() == time.February && now.Day() == 28 && !isLeap(now.Year()) {
		query = `SELECT guild_id, user_id FROM birthdays WHERE month = 2 AND day IN (28, 29)`
		args = nil
	}
	rows, err := m.app.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	byGuild := map[snowflake.ID][]snowflake.ID{}
	for rows.Next() {
		var g, u int64
		if err := rows.Scan(&g, &u); err != nil {
			rows.Close()
			return err
		}
		byGuild[snowflake.ID(g)] = append(byGuild[snowflake.ID(g)], snowflake.ID(u))
	}
	rows.Close()

	for guildID, users := range byGuild {
		cfg, err := m.app.Settings.Get(ctx, guildID)
		if err != nil || cfg.BirthdayChannel == 0 {
			continue
		}
		var present []snowflake.ID
		for _, u := range users {
			if _, ok := m.app.Client.Caches.Member(guildID, u); ok {
				present = append(present, u)
			}
		}
		if len(present) == 0 {
			continue
		}
		mentions := make([]string, len(present))
		for i, u := range present {
			mentions[i] = discord.UserMention(u)
			if cfg.BirthdayRole != 0 {
				if err := m.app.Client.Rest.AddMemberRole(guildID, u, cfg.BirthdayRole, rest.WithReason("Birthday")); err == nil {
					_, _ = m.app.Scheduler.Schedule(ctx, jobUnrole, now.Add(24*time.Hour),
						map[string]snowflake.ID{"guild_id": guildID, "user_id": u, "role_id": cfg.BirthdayRole},
						scheduler.ScheduleOpts{GuildID: guildID, Key: fmt.Sprintf("birthday-role:%d:%d", guildID, u)})
				}
			}
		}
		if _, err := m.app.Client.Rest.CreateMessage(cfg.BirthdayChannel, discord.MessageCreate{
			Content:         fmt.Sprintf("🎂 Happy birthday %s! 🎉", strings.Join(mentions, ", ")),
			AllowedMentions: &discord.AllowedMentions{Users: present},
		}); err != nil {
			m.app.Logger.Warn("birthday announcement", slog.Any("err", err), slog.String("guild", guildID.String()))
		}
	}
	return nil
}

func (m *Module) runUnrole(_ context.Context, job scheduler.Job) error {
	var p map[string]snowflake.ID
	if err := job.Decode(&p); err != nil {
		return nil
	}
	err := m.app.Client.Rest.RemoveMemberRole(p["guild_id"], p["user_id"], p["role_id"], rest.WithReason("Birthday over"))
	if app.IsNotFound(err) || app.IsForbidden(err) {
		return nil
	}
	return err
}
