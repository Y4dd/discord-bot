// Package reminders implements /remind using the persistent scheduler (no extra tables).
package reminders

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/scheduler"
)

const (
	jobFire     = "reminders.fire"
	maxPerUser  = 25
	maxHorizon  = 365 * 24 * time.Hour
	minReminder = 10 * time.Second
)

type Module struct{ app *app.App }

func New(a *app.App) *Module { return &Module{app: a} }

func (m *Module) Name() string { return "reminders" }

type payload struct {
	UserID    snowflake.ID `json:"user_id"`
	ChannelID snowflake.ID `json:"channel_id"`
	Text      string       `json:"text"`
	DM        bool         `json:"dm"`
	CreatedAt int64        `json:"created_at"`
}

func (m *Module) Commands() []discord.ApplicationCommandCreate {
	return []discord.ApplicationCommandCreate{
		discord.SlashCommandCreate{
			Name: "remind", Description: "Get reminded of something later, here or in DMs", Contexts: app.GuildOnly,
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionSubCommand{
					Name: "me", Description: "Set a reminder",
					Options: []discord.ApplicationCommandOption{
						discord.ApplicationCommandOptionString{Name: "when", Description: "In how long (2h30m, 3d) or when (18:00, friday 9am, 2026-12-01 09:00)", Required: true},
						discord.ApplicationCommandOptionString{Name: "text", Description: "What to remind you about", Required: true, MaxLength: app.Ptr(1000)},
						discord.ApplicationCommandOptionString{Name: "timezone", Description: "Timezone for an absolute time (default: yours, or the server's)", Autocomplete: true},
						discord.ApplicationCommandOptionBool{Name: "dm", Description: "Remind me in DMs instead of this channel"},
					},
				},
				discord.ApplicationCommandOptionSubCommand{Name: "list", Description: "List your reminders"},
				discord.ApplicationCommandOptionSubCommand{
					Name: "cancel", Description: "Cancel a reminder",
					Options: []discord.ApplicationCommandOption{
						discord.ApplicationCommandOptionInt{Name: "id", Description: "Reminder ID from /remind list", Required: true, Autocomplete: true},
					},
				},
			},
		},
	}
}

func (m *Module) Register(r handler.Router) {
	r.Route("/remind", func(r handler.Router) {
		r.SlashCommand("/me", m.create)
		r.SlashCommand("/list", m.list)
		r.SlashCommand("/cancel", m.cancel)
		r.Autocomplete("/cancel", m.autocomplete)
		r.Autocomplete("/me", app.TimezoneAutocomplete("timezone"))
	})
}

func (m *Module) Jobs() map[string]scheduler.HandlerFunc {
	return map[string]scheduler.HandlerFunc{jobFire: m.fire}
}

func keyPrefix(guildID, userID snowflake.ID) string {
	return fmt.Sprintf("remind:%d:%d:", guildID, userID)
}

// ParseWhen accepts a relative duration or an absolute date-time in loc.
func ParseWhen(s string, loc *time.Location, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.ToLower(s)), "in "))
	if d, err := app.ParseDuration(s); err == nil {
		return now.Add(d), nil
	}
	t, err := app.ParseDateTime(s, loc, now)
	if err != nil {
		return time.Time{}, fmt.Errorf("couldn't understand %q: use a duration like 2h30m, a time like 18:00, tomorrow 9am or friday 9am, or a date like 2026-12-01 09:00", s)
	}
	return t, nil
}

func (m *Module) create(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	tzName, _, err := m.app.UserTimezone(e.Ctx, *e.GuildID(), e.User().ID)
	if err != nil {
		return err
	}
	loc := app.LoadLocation(tzName)
	if tz, ok := d.OptString("timezone"); ok {
		if !app.ValidTimezone(tz) {
			return app.Errorf("Unknown timezone %q.", tz)
		}
		loc = app.LoadLocation(tz)
	}
	if !d.Bool("dm") {
		if err := app.RequireCanPost(e); err != nil {
			return app.Errorf("%v Add `dm:True` to be reminded in DMs.", err)
		}
	}
	now := time.Now()
	at, err := ParseWhen(d.String("when"), loc, now)
	if err != nil {
		return app.Errorf("%v", err)
	}
	if at.Sub(now) < minReminder {
		return app.Errorf("That time is in the past (or too soon).")
	}
	if at.Sub(now) > maxHorizon {
		return app.Errorf("Reminders can be at most a year ahead.")
	}
	guildID, userID := *e.GuildID(), e.User().ID
	existing, err := m.app.Scheduler.Pending(e.Ctx, guildID, jobFire, keyPrefix(guildID, userID))
	if err != nil {
		return err
	}
	if len(existing) >= maxPerUser {
		return app.Errorf("You already have %d reminders. Cancel some first.", maxPerUser)
	}
	p := payload{UserID: userID, ChannelID: e.Channel().ID(), Text: d.String("text"), DM: d.Bool("dm"), CreatedAt: now.Unix()}
	if p.DM {
		// Discord only tells whether someone accepts DMs when one is sent.
		err := m.dm(userID, discord.MessageCreate{Content: "⏰ I'll remind you here " + app.Timestamp(at, "R") + "."})
		if app.IsForbidden(err) {
			return app.Errorf("I can't DM you. Allow direct messages in this server's privacy settings, or leave out `dm`.")
		}
		if err != nil {
			return err
		}
	}
	key := keyPrefix(guildID, userID) + e.ID().String()
	id, err := m.app.Scheduler.Schedule(e.Ctx, jobFire, at, p, scheduler.ScheduleOpts{GuildID: guildID, Key: key})
	if err != nil {
		return err
	}
	return e.CreateMessage(app.Success("I'll remind you %s (%s). Reminder ID: `%d`", app.Timestamp(at, "R"), app.Timestamp(at, "f"), id))
}

func (m *Module) fire(_ context.Context, job scheduler.Job) error {
	var p payload
	if err := job.Decode(&p); err != nil {
		return nil
	}
	content := fmt.Sprintf("⏰ %s, you asked me to remind you %s:\n> %s",
		discord.UserMention(p.UserID), app.Timestamp(time.Unix(p.CreatedAt, 0), "R"), strings.ReplaceAll(p.Text, "\n", "\n> "))
	msg := discord.MessageCreate{Content: content, AllowedMentions: &discord.AllowedMentions{Users: []snowflake.ID{p.UserID}}}
	if p.DM {
		if err := m.dm(p.UserID, msg); !app.IsForbidden(err) {
			return err
		}
		// They closed their DMs. They asked for a private reminder, so don't post its text.
		msg.Content = fmt.Sprintf("⏰ %s, a reminder you set %s is due, but you don't accept my DMs any more.",
			discord.UserMention(p.UserID), app.Timestamp(time.Unix(p.CreatedAt, 0), "R"))
	}
	_, err := m.app.Client.Rest.CreateMessage(p.ChannelID, msg)
	if !p.DM && (app.IsForbidden(err) || app.IsNotFound(err)) {
		err = m.dm(p.UserID, msg) // the channel is gone or closed to the bot
	}
	if app.IsForbidden(err) || app.IsNotFound(err) {
		return nil // nowhere left to reach them
	}
	return err
}

func (m *Module) dm(userID snowflake.ID, msg discord.MessageCreate) error {
	ch, err := m.app.Client.Rest.CreateDMChannel(userID)
	if err == nil {
		_, err = m.app.Client.Rest.CreateMessage(ch.ID(), msg)
	}
	return err
}

func (m *Module) list(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	jobs, err := m.app.Scheduler.Pending(e.Ctx, *e.GuildID(), jobFire, keyPrefix(*e.GuildID(), e.User().ID))
	if err != nil {
		return err
	}
	if len(jobs) == 0 {
		return e.CreateMessage(app.Ephemeral("You have no reminders."))
	}
	var b strings.Builder
	for _, j := range jobs {
		var p payload
		_ = j.Decode(&p)
		fmt.Fprintf(&b, "`%d` · %s · %s\n", j.ID, app.Timestamp(j.RunAt, "R"), app.Truncate(p.Text, 60))
	}
	return e.CreateMessage(discord.MessageCreate{
		Embeds: []discord.Embed{{Title: "Your reminders", Description: b.String(), Color: app.ColorInfo}},
		Flags:  discord.MessageFlagEphemeral,
	})
}

func (m *Module) cancel(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	id := int64(d.Int("id"))
	jobs, err := m.app.Scheduler.Pending(e.Ctx, *e.GuildID(), jobFire, keyPrefix(*e.GuildID(), e.User().ID))
	if err != nil {
		return err
	}
	for _, j := range jobs {
		if j.ID == id {
			if err := m.app.Scheduler.Cancel(e.Ctx, id); err != nil {
				return err
			}
			return e.CreateMessage(app.Success("Cancelled reminder `%d`.", id))
		}
	}
	return app.Errorf("You don't have a reminder with ID %d.", id)
}

func (m *Module) autocomplete(e *handler.AutocompleteEvent) error {
	jobs, err := m.app.Scheduler.Pending(e.Ctx, *e.GuildID(), jobFire, keyPrefix(*e.GuildID(), e.User().ID))
	if err != nil {
		return err
	}
	tz, _, err := m.app.UserTimezone(e.Ctx, *e.GuildID(), e.User().ID)
	if err != nil {
		return err
	}
	loc := app.LoadLocation(tz)
	var choices []discord.AutocompleteChoice
	for _, j := range jobs {
		if len(choices) == 25 {
			break
		}
		var p payload
		_ = j.Decode(&p)
		name := app.Truncate(fmt.Sprintf("%d · %s · %s", j.ID, j.RunAt.In(loc).Format("Jan 2 15:04"), p.Text), 100)
		choices = append(choices, discord.AutocompleteChoiceInt{Name: name, Value: int(j.ID)})
	}
	return e.AutocompleteResult(choices)
}
