// Package birthdays stores member birthdays and announces them daily.
package birthdays

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/guildcfg"
	"github.com/Y4dd/jester/internal/scheduler"
)

const (
	jobTick    = "birthdays.tick"
	jobUnrole  = "birthdays.unrole"
	tickKey    = "birthdays:tick"
	legacyKey  = "birthdays:daily" // single 09:00 UTC job from before per-server timezones
	announceAt = 9                 // local hour (server timezone) for announcements
)

type Module struct{ app *app.App }

func New(a *app.App) *Module { return &Module{app: a} }

func (m *Module) Name() string { return "birthdays" }

func (m *Module) Commands() []discord.ApplicationCommandCreate {
	return []discord.ApplicationCommandCreate{
		discord.SlashCommandCreate{
			Name: "birthday", Description: "Save your birthday and see whose is next", Contexts: app.GuildOnly,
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
	return map[string]scheduler.HandlerFunc{jobTick: m.runTick, jobUnrole: m.runUnrole}
}

// Start makes sure the hourly tick exists. A tick missed while offline runs on startup.
func (m *Module) Start() error {
	ctx := context.Background()
	if _, err := m.app.Scheduler.CancelKey(ctx, legacyKey); err != nil {
		return err
	}
	pending, err := m.app.Scheduler.Pending(ctx, 0, jobTick, tickKey)
	if err != nil {
		return err
	}
	if len(pending) > 0 {
		return nil
	}
	_, err = m.app.Scheduler.Schedule(ctx, jobTick, time.Now(), nil, scheduler.ScheduleOpts{Key: tickKey})
	return err
}

// NextTick returns the next top of the hour strictly after now.
func NextTick(now time.Time) time.Time {
	return now.Truncate(time.Hour).Add(time.Hour)
}

// DueDate returns the local date, and whether it is at or past the hour to announce that day's birthdays.
func DueDate(now time.Time, loc *time.Location) (time.Time, bool) {
	local := now.In(loc)
	return local, local.Hour() >= announceAt
}

// calendarDay is the local date as a plain day, to compare with nextOccurrence.
func calendarDay(local time.Time) time.Time {
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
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
	cfg, err := m.app.Settings.Get(e.Ctx, *e.GuildID())
	if err != nil {
		return err
	}
	if _, err := m.app.DB.ExecContext(e.Ctx,
		`INSERT INTO birthdays (guild_id, user_id, month, day) VALUES (?, ?, ?, ?)
		 ON CONFLICT (guild_id, user_id) DO UPDATE SET month = excluded.month, day = excluded.day`,
		int64(*e.GuildID()), int64(e.User().ID), month, day); err != nil {
		return err
	}
	if now := time.Now(); nextOccurrence(calendarDay(now.In(cfg.Loc())), month, day).Equal(calendarDay(now.In(cfg.Loc()))) {
		// It's today, and the others may have been announced already, so look again now.
		if _, err := m.app.Scheduler.Schedule(e.Ctx, jobTick, now, nil, scheduler.ScheduleOpts{Key: tickKey}); err != nil {
			return err
		}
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
	if err := e.DeferCreateMessage(true); err != nil { // there can be many members to look up
		return err
	}
	rows, err := m.app.DB.QueryContext(e.Ctx, `SELECT user_id, month, day FROM birthdays WHERE guild_id = ?`, int64(*e.GuildID()))
	if err != nil {
		return err
	}
	defer rows.Close()
	type bd struct {
		user snowflake.ID
		next time.Time
	}
	cfg, err := m.app.Settings.Get(e.Ctx, *e.GuildID())
	if err != nil {
		return err
	}
	today := calendarDay(time.Now().In(cfg.Loc()))
	var list []bd
	for rows.Next() {
		var uid int64
		var month, day int
		if err := rows.Scan(&uid, &month, &day); err != nil {
			return err
		}
		list = append(list, bd{snowflake.ID(uid), nextOccurrence(today, month, day)})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	slices.SortFunc(list, func(a, b bd) int { return a.next.Compare(b.next) })
	var b strings.Builder
	shown := 0
	for _, x := range list {
		if shown == 15 {
			break
		}
		// shortcut: one request for each member the bot hasn't seen, ask for all at once if this gets slow
		if here, err := app.IsMember(e.Ctx, m.app.Client, *e.GuildID(), x.user); err != nil {
			return err
		} else if !here {
			continue // kept for when they come back
		}
		shown++
		when := x.next.Format("Jan 2")
		if x.next.Equal(today) {
			when = "**today** 🎉"
		}
		fmt.Fprintf(&b, "%s · %s\n", when, discord.UserMention(x.user))
	}
	if shown == 0 {
		b.WriteString("No birthdays saved yet. Add yours with `/birthday set`.")
	}
	_, err = e.UpdateInteractionResponse(discord.MessageUpdate{
		Embeds: &[]discord.Embed{{Title: "🎂 Upcoming birthdays", Description: b.String(), Color: app.ColorInfo}},
	})
	return err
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

func (m *Module) runTick(ctx context.Context, _ scheduler.Job) error {
	now := time.Now()
	// Reschedule first so a failure below doesn't stop future announcements.
	if _, err := m.app.Scheduler.Schedule(ctx, jobTick, NextTick(now), nil, scheduler.ScheduleOpts{Key: tickKey}); err != nil {
		return err
	}
	// Two days, because the date is a local one. Kept any longer it would give away birthdays that were removed.
	if _, err := m.app.DB.ExecContext(ctx, `DELETE FROM birthday_greetings WHERE date < ?`, now.AddDate(0, 0, -2).UTC().Format(time.DateOnly)); err != nil {
		return err
	}
	rows, err := m.app.DB.QueryContext(ctx, `SELECT DISTINCT guild_id FROM birthdays`)
	if err != nil {
		return err
	}
	var guilds []snowflake.ID
	for rows.Next() {
		var g int64
		if err := rows.Scan(&g); err != nil {
			rows.Close()
			return err
		}
		guilds = append(guilds, snowflake.ID(g))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	for _, g := range guilds {
		cfg, err := m.app.Settings.Get(ctx, g)
		if err != nil || cfg.BirthdayChannel == 0 {
			continue
		}
		local, due := DueDate(now, cfg.Loc())
		if !due {
			continue
		}
		if err := m.announce(ctx, g, cfg, local); err != nil {
			m.app.Logger.Warn("birthday announcement", slog.Any("err", err), slog.String("guild", g.String())) // retried next tick
		}
	}
	return nil
}

// announce posts today's birthdays (local date) that weren't posted yet for one guild and grants the birthday role.
func (m *Module) announce(ctx context.Context, guildID snowflake.ID, cfg guildcfg.Settings, local time.Time) error {
	query := `SELECT user_id FROM birthdays WHERE guild_id = ? AND month = ? AND day = ?`
	args := []any{int64(guildID), int(local.Month()), local.Day()}
	if local.Month() == time.February && local.Day() == 28 && !isLeap(local.Year()) {
		query = `SELECT user_id FROM birthdays WHERE guild_id = ? AND month = 2 AND day IN (28, 29)`
		args = []any{int64(guildID)}
	}
	date := local.Format(time.DateOnly)
	query += ` AND NOT EXISTS (SELECT 1 FROM birthday_greetings g WHERE g.guild_id = birthdays.guild_id AND g.user_id = birthdays.user_id AND g.date = ?)`
	rows, err := m.app.DB.QueryContext(ctx, query, append(args, date)...)
	if err != nil {
		return err
	}
	var born []snowflake.ID
	for rows.Next() {
		var u int64
		if err := rows.Scan(&u); err != nil {
			rows.Close()
			return err
		}
		born = append(born, snowflake.ID(u))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var present []snowflake.ID // without the people who left
	for _, u := range born {
		ok, err := app.IsMember(ctx, m.app.Client, guildID, u)
		if err != nil {
			return err
		}
		if ok {
			present = append(present, u)
		}
	}
	if len(present) == 0 {
		return nil
	}
	mentions := make([]string, len(present))
	for i, u := range present {
		mentions[i] = discord.UserMention(u)
		if cfg.BirthdayRole != 0 {
			// Scheduled before the role is given, or it could stay forever.
			if _, err := m.app.Scheduler.Schedule(ctx, jobUnrole, time.Now().Add(24*time.Hour),
				map[string]snowflake.ID{"guild_id": guildID, "user_id": u, "role_id": cfg.BirthdayRole},
				scheduler.ScheduleOpts{GuildID: guildID, Key: fmt.Sprintf("birthday-role:%d:%d", guildID, u)}); err != nil {
				return err
			}
			err := m.app.Client.Rest.AddMemberRole(guildID, u, cfg.BirthdayRole, rest.WithReason("Birthday"))
			if app.IsNotFound(err) || app.IsForbidden(err) { // trying again won't help, so congratulate them without it
				m.app.Logger.Warn("birthday role", slog.Any("err", err), slog.String("guild", guildID.String()))
				continue
			}
			if err != nil {
				return err
			}
		}
	}
	_, err = m.app.Client.Rest.CreateMessage(cfg.BirthdayChannel, discord.MessageCreate{
		Content:         fmt.Sprintf("🎂 Happy birthday %s! 🎉", strings.Join(mentions, ", ")),
		AllowedMentions: &discord.AllowedMentions{Users: present},
	})
	if err != nil {
		return err
	}
	for _, u := range present {
		if _, err := m.app.DB.ExecContext(ctx, `INSERT OR REPLACE INTO birthday_greetings (guild_id, user_id, date) VALUES (?, ?, ?)`,
			int64(guildID), int64(u), date); err != nil {
			return err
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
