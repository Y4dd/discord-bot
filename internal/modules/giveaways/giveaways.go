// Package giveaways runs button-entry giveaways that end via the scheduler.
package giveaways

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

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/scheduler"
)

const (
	jobEnd  = "giveaways.end"
	jobTell = "giveaways.tell" // announces a result that couldn't be posted right away
)

type Module struct {
	app *app.App
	mu  app.GuildLocks // held while drawing, so the timer and /giveaway end can't both pick winners
}

func New(a *app.App) *Module { return &Module{app: a} }

func (m *Module) Name() string { return "giveaways" }

type giveaway struct {
	ID        int64
	GuildID   snowflake.ID
	ChannelID snowflake.ID
	MessageID snowflake.ID
	Prize     string
	Winners   int
	HostID    snowflake.ID
	EndsAt    time.Time
	Status    string
	WinnerIDs []snowflake.ID
}

func (m *Module) Commands() []discord.ApplicationCommandCreate {
	idOpt := discord.ApplicationCommandOptionInt{Name: "giveaway", Description: "Giveaway", Required: true, Autocomplete: true}
	return []discord.ApplicationCommandCreate{
		discord.SlashCommandCreate{
			Name: "giveaway", Description: "Start, end and reroll giveaways", Contexts: app.GuildOnly,
			DefaultMemberPermissions: app.Perms(discord.PermissionManageGuild),
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionSubCommand{
					Name: "start", Description: "Start a giveaway in this channel",
					Options: []discord.ApplicationCommandOption{
						discord.ApplicationCommandOptionString{Name: "prize", Description: "What's being given away", Required: true, MaxLength: app.Ptr(200)},
						discord.ApplicationCommandOptionString{Name: "duration", Description: "How long it runs, e.g. 1h, 2d", Required: true},
						discord.ApplicationCommandOptionInt{Name: "winners", Description: "Number of winners (default 1)", MinValue: app.Ptr(1), MaxValue: app.Ptr(20)},
					},
				},
				discord.ApplicationCommandOptionSubCommand{Name: "end", Description: "End a giveaway now", Options: []discord.ApplicationCommandOption{idOpt}},
				discord.ApplicationCommandOptionSubCommand{
					Name: "reroll", Description: "Pick new winners for an ended giveaway",
					Options: []discord.ApplicationCommandOption{idOpt,
						discord.ApplicationCommandOptionUser{Name: "replace", Description: "Replace only this winner (default: all of them)"}},
				},
			},
		},
	}
}

func (m *Module) Register(r handler.Router) {
	r.Route("/giveaway", func(r handler.Router) {
		r.SlashCommand("/start", m.start)
		r.SlashCommand("/end", m.endNow)
		r.SlashCommand("/reroll", m.reroll)
		r.Autocomplete("/end", m.autocomplete("running"))
		r.Autocomplete("/reroll", m.autocomplete("ended"))
	})
	r.ButtonComponent("/giveaway-enter/{id}", m.enter)
}

func (m *Module) Jobs() map[string]scheduler.HandlerFunc {
	return map[string]scheduler.HandlerFunc{jobEnd: m.runEnd, jobTell: m.runTell}
}

// ---- storage ----

func (m *Module) load(ctx context.Context, id int64) (*giveaway, error) {
	g := &giveaway{}
	var guild, channel, msg, host, ends int64
	var winners string
	err := m.app.DB.QueryRowContext(ctx,
		`SELECT id, guild_id, channel_id, message_id, prize, winners, host_id, ends_at, status, winner_ids FROM giveaways WHERE id = ?`, id).
		Scan(&g.ID, &guild, &channel, &msg, &g.Prize, &g.Winners, &host, &ends, &g.Status, &winners)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	g.GuildID, g.ChannelID, g.MessageID, g.HostID = snowflake.ID(guild), snowflake.ID(channel), snowflake.ID(msg), snowflake.ID(host)
	g.EndsAt = time.Unix(ends, 0)
	for _, s := range strings.Split(winners, ",") {
		if id, err := snowflake.Parse(s); err == nil {
			g.WinnerIDs = append(g.WinnerIDs, id)
		}
	}
	return g, nil
}

func (m *Module) loadInGuild(ctx context.Context, guildID snowflake.ID, id int64) (*giveaway, error) {
	g, err := m.load(ctx, id)
	if err != nil {
		return nil, err
	}
	if g == nil || g.GuildID != guildID {
		return nil, app.Errorf("Giveaway #%d not found.", id)
	}
	return g, nil
}

// undrawn lists who entered and hasn't won yet, including those a reroll has replaced since.
func (m *Module) undrawn(ctx context.Context, id int64) ([]snowflake.ID, error) {
	rows, err := m.app.DB.QueryContext(ctx, `SELECT user_id FROM giveaway_entries WHERE giveaway_id = ? AND NOT drawn`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []snowflake.ID
	for rows.Next() {
		var uid int64
		if err := rows.Scan(&uid); err != nil {
			return nil, err
		}
		out = append(out, snowflake.ID(uid))
	}
	return out, rows.Err()
}

func (m *Module) entryCount(ctx context.Context, id int64) int {
	var n int
	_ = m.app.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM giveaway_entries WHERE giveaway_id = ?`, id).Scan(&n)
	return n
}

// ---- rendering ----

func (g *giveaway) embed(entries int) discord.Embed {
	desc := fmt.Sprintf("Click the button to enter!\n\nEnds %s (%s)\nHosted by %s\nWinners: **%d** · Entries: **%d**",
		app.Timestamp(g.EndsAt, "R"), app.Timestamp(g.EndsAt, "f"), discord.UserMention(g.HostID), g.Winners, entries)
	color := app.ColorInfo
	if g.Status == "ended" {
		color = app.ColorSuccess
		winners := "No valid entries 😢"
		if len(g.WinnerIDs) > 0 {
			winners = mentions(g.WinnerIDs)
		}
		desc = fmt.Sprintf("Ended %s\nHosted by %s\nEntries: **%d**\n\n🏆 **Winners:** %s",
			app.Timestamp(g.EndsAt, "R"), discord.UserMention(g.HostID), entries, winners)
	}
	return discord.Embed{Title: "🎉 " + g.Prize, Description: desc, Color: color,
		Footer: &discord.EmbedFooter{Text: fmt.Sprintf("Giveaway #%d", g.ID)}}
}

func (g *giveaway) components() []discord.LayoutComponent {
	btn := discord.NewPrimaryButton("🎉 Enter", fmt.Sprintf("/giveaway-enter/%d", g.ID))
	if g.Status == "ended" {
		btn = btn.AsDisabled()
	}
	return []discord.LayoutComponent{discord.NewActionRow(btn)}
}

func mentions(ids []snowflake.ID) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = discord.UserMention(id)
	}
	return strings.Join(parts, ", ")
}

// ---- commands ----

func (m *Module) start(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	dur, err := app.ParseDuration(d.String("duration"))
	if err != nil {
		return app.Errorf("Invalid duration: %v", err)
	}
	if dur < time.Minute || dur > 60*24*time.Hour {
		return app.Errorf("Giveaways must run between 1 minute and 60 days.")
	}
	winners := 1
	if w, ok := d.OptInt("winners"); ok {
		winners = w
	}
	g := &giveaway{GuildID: *e.GuildID(), ChannelID: e.Channel().ID(), Prize: d.String("prize"), Winners: winners,
		HostID: e.User().ID, EndsAt: time.Now().Add(dur).Truncate(time.Second), Status: "running"}
	res, err := m.app.DB.ExecContext(e.Ctx,
		`INSERT INTO giveaways (guild_id, channel_id, prize, winners, host_id, ends_at) VALUES (?, ?, ?, ?, ?, ?)`,
		int64(g.GuildID), int64(g.ChannelID), g.Prize, g.Winners, int64(g.HostID), g.EndsAt.Unix())
	if err != nil {
		return err
	}
	g.ID, _ = res.LastInsertId()
	key := fmt.Sprintf("giveaway:%d", g.ID)
	undo := func() {
		_, _ = m.app.Scheduler.CancelKey(e.Ctx, key)
		_, _ = m.app.DB.ExecContext(e.Ctx, `DELETE FROM giveaways WHERE id = ?`, g.ID)
	}
	// Before posting it, or a giveaway that never ends could be left behind.
	if _, err := m.app.Scheduler.Schedule(e.Ctx, jobEnd, g.EndsAt, map[string]int64{"id": g.ID},
		scheduler.ScheduleOpts{GuildID: g.GuildID, Key: key}); err != nil {
		undo()
		return err
	}
	msg, err := e.Client().Rest.CreateMessage(g.ChannelID, discord.MessageCreate{
		Embeds: []discord.Embed{g.embed(0)}, Components: g.components(), AllowedMentions: &discord.AllowedMentions{},
	})
	if err != nil {
		undo()
		return fmt.Errorf("post giveaway: %w", err)
	}
	if _, err := m.app.DB.ExecContext(e.Ctx, `UPDATE giveaways SET message_id = ? WHERE id = ?`, int64(msg.ID), g.ID); err != nil {
		_ = e.Client().Rest.DeleteMessage(g.ChannelID, msg.ID)
		undo()
		return err
	}
	return e.CreateMessage(app.Success("Giveaway **#%d** started.", g.ID))
}

func (m *Module) enter(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	id, _ := strconv.ParseInt(e.Vars["id"], 10, 64)
	g, err := m.load(e.Ctx, id)
	if err != nil {
		return err
	}
	if g == nil || g.Status != "running" || time.Now().After(g.EndsAt) {
		return app.Errorf("This giveaway has ended.")
	}
	// Checked again by the database: the draw may have started since.
	const open = `EXISTS (SELECT 1 FROM giveaways WHERE id = ?1 AND status = 'running' AND ends_at > unixepoch())`
	res, err := m.app.DB.ExecContext(e.Ctx, `INSERT INTO giveaway_entries (giveaway_id, user_id) SELECT ?1, ?2 WHERE `+open+` ON CONFLICT DO NOTHING`, g.ID, int64(e.User().ID))
	if err != nil {
		return err
	}
	msg := "🎉 You're entered! Good luck."
	if n, _ := res.RowsAffected(); n == 0 {
		res, err := m.app.DB.ExecContext(e.Ctx, `DELETE FROM giveaway_entries WHERE giveaway_id = ?1 AND user_id = ?2 AND `+open, g.ID, int64(e.User().ID))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return app.Errorf("This giveaway has ended.")
		}
		msg = "You left the giveaway."
	}
	// Updating the count is the answer itself: Discord slows down other edits when many people enter at once.
	if err := e.UpdateMessage(discord.MessageUpdate{Embeds: &[]discord.Embed{g.embed(m.entryCount(e.Ctx, g.ID))}}); err != nil {
		return err
	}
	_, err = e.CreateFollowupMessage(app.Ephemeral("%s", msg))
	return err
}

func (m *Module) runEnd(ctx context.Context, job scheduler.Job) error {
	var p struct{ ID int64 }
	if err := job.Decode(&p); err != nil {
		return nil
	}
	err := m.finish(ctx, job.GuildID, p.ID)
	if result := (*app.UserError)(nil); errors.As(err, &result) { // drawn, but it couldn't be posted
		return m.tellHost(ctx, p.ID, result)
	}
	return err
}

// tellHost sends a result that can't be posted to whoever started the giveaway, when no one is waiting for an answer.
// Best effort: they may not accept DMs.
func (m *Module) tellHost(ctx context.Context, id int64, result error) error {
	g, err := m.load(ctx, id)
	if err != nil || g == nil {
		return err
	}
	dm, err := m.app.Client.Rest.CreateDMChannel(g.HostID)
	if err == nil {
		_, err = m.app.Client.Rest.CreateMessage(dm.ID(), discord.MessageCreate{
			Content: "🎉 " + g.Prize + "\n" + result.Error(), AllowedMentions: &discord.AllowedMentions{}})
	}
	if err != nil {
		m.app.Logger.Warn("tell host about giveaway result", slog.Any("err", err), slog.Int64("giveaway", id))
	}
	return nil
}

// finish picks winners, edits the giveaway message and announces the result. If only that fails, trying again does nothing.
func (m *Module) finish(ctx context.Context, guildID snowflake.ID, id int64) error {
	defer m.mu.Lock(guildID)()
	g, err := m.load(ctx, id)
	if err != nil || g == nil || g.Status != "running" {
		return err
	}
	// Closed first: the draw can take a while, and who enters or leaves meanwhile would be told something untrue.
	if _, err := m.app.DB.ExecContext(ctx, `UPDATE giveaways SET ends_at = MIN(ends_at, unixepoch()) WHERE id = ?`, g.ID); err != nil {
		return err
	}
	if g.WinnerIDs, err = m.draw(ctx, g, g.Winners); err != nil {
		_, dbErr := m.app.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE giveaways SET ends_at = ? WHERE id = ?`, g.EndsAt.Unix(), g.ID)
		return errors.Join(err, dbErr)
	}
	g.Status = "ended"
	g.EndsAt = time.Now()
	if err := m.saveResult(ctx, g); err != nil {
		return err
	}
	if err := m.tell(ctx, g, m.entryCount(ctx, g.ID), "", g.WinnerIDs); err != nil {
		m.app.Logger.Warn("announce giveaway result", slog.Any("err", err), slog.Int64("giveaway", g.ID))
		return notPosted(g, g.WinnerIDs)
	}
	return nil
}

// notPosted tells whoever ended, rerolled or hosts the giveaway who won, because nobody else will hear about it.
func notPosted(g *giveaway, winners []snowflake.ID) error {
	won := "Nobody won."
	if len(winners) > 0 {
		won = "Won by " + mentions(winners) + ". Please tell them yourself."
	}
	return app.Errorf("Giveaway #%d is drawn, but I can't post the result in %s. %s", g.ID, discord.ChannelMention(g.ChannelID), won)
}

type tellPayload struct {
	ID      int64
	Prefix  string
	Winners []snowflake.ID
}

// tell announces a saved result, now or, if Discord has problems, by a job that keeps trying. A result that is still
// waiting for that is out of date, so this replaces it. It only fails if the bot can't post in the channel.
func (m *Module) tell(ctx context.Context, g *giveaway, entries int, prefix string, winners []snowflake.ID) error {
	key := fmt.Sprintf("giveaway-tell:%d", g.ID)
	if _, err := m.app.Scheduler.CancelKey(ctx, key); err != nil {
		return err
	}
	err := m.announce(g, entries, prefix, winners)
	if err == nil || app.IsNotFound(err) || app.IsForbidden(err) {
		return err
	}
	_, err = m.app.Scheduler.Schedule(ctx, jobTell, time.Now().Add(time.Minute), tellPayload{g.ID, prefix, winners},
		scheduler.ScheduleOpts{GuildID: g.GuildID, Key: key})
	return err
}

func (m *Module) runTell(ctx context.Context, job scheduler.Job) error {
	var p tellPayload
	if err := job.Decode(&p); err != nil {
		return nil
	}
	defer m.mu.Lock(job.GuildID)()
	g, err := m.load(ctx, p.ID)
	if err != nil || g == nil {
		return err
	}
	err = m.announce(g, m.entryCount(ctx, g.ID), p.Prefix, p.Winners)
	if app.IsNotFound(err) || app.IsForbidden(err) { // the channel is gone or closed to the bot
		return m.tellHost(ctx, g.ID, notPosted(g, p.Winners))
	}
	return err
}

func (m *Module) saveResult(ctx context.Context, g *giveaway) error {
	ids := make([]string, len(g.WinnerIDs))
	for i, id := range g.WinnerIDs {
		ids[i] = id.String()
	}
	tx, err := m.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range g.WinnerIDs {
		if _, err := tx.ExecContext(ctx, `UPDATE giveaway_entries SET drawn = 1 WHERE giveaway_id = ? AND user_id = ?`, g.ID, int64(id)); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE giveaways SET status = ?, winner_ids = ?, ends_at = ? WHERE id = ?`,
		g.Status, strings.Join(ids, ","), g.EndsAt.Unix(), g.ID); err != nil {
		return err
	}
	return tx.Commit()
}

// announce updates the giveaway message and congratulates winners, the ones who haven't been told yet.
func (m *Module) announce(g *giveaway, entries int, prefix string, winners []snowflake.ID) error {
	_, _ = m.app.Client.Rest.UpdateMessage(g.ChannelID, g.MessageID, discord.MessageUpdate{
		Embeds: &[]discord.Embed{g.embed(entries)}, Components: app.Ptr(g.components()),
	})
	text := fmt.Sprintf("%sNo one entered the giveaway for **%s**.", prefix, g.Prize)
	if len(winners) > 0 {
		text = fmt.Sprintf("%s🎉 Congratulations %s! You won **%s**!", prefix, mentions(winners), g.Prize)
	}
	msg := discord.MessageCreate{
		Content: text, AllowedMentions: &discord.AllowedMentions{Users: winners},
		MessageReference: &discord.MessageReference{MessageID: &g.MessageID},
	}
	_, err := m.app.Client.Rest.CreateMessage(g.ChannelID, msg)
	if app.IsInvalid(err) { // the giveaway's message was deleted, so there is nothing to reply to
		msg.MessageReference = nil
		_, err = m.app.Client.Rest.CreateMessage(g.ChannelID, msg)
	}
	return err
}

// draw picks up to n new winners who are still in the server.
func (m *Module) draw(ctx context.Context, g *giveaway, n int) ([]snowflake.ID, error) {
	pool, err := m.undrawn(ctx, g.ID)
	if err != nil {
		return nil, err
	}
	rand.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
	var winners []snowflake.ID
	for _, u := range pool {
		if len(winners) == n {
			break
		}
		ok, err := app.IsMember(ctx, m.app.Client, g.GuildID, u)
		if err != nil {
			return nil, err
		}
		if ok {
			winners = append(winners, u)
		}
	}
	return winners, nil
}

func (m *Module) endNow(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	g, err := m.loadInGuild(e.Ctx, *e.GuildID(), int64(d.Int("giveaway")))
	if err != nil {
		return err
	}
	if g.Status != "running" {
		return app.Errorf("That giveaway already ended. Use `/giveaway reroll` to pick new winners.")
	}
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	if err := m.finish(e.Ctx, g.GuildID, g.ID); err != nil {
		return err // the timer still ends it
	}
	_, _ = m.app.Scheduler.CancelKey(e.Ctx, fmt.Sprintf("giveaway:%d", g.ID))
	return done(e, "Ended giveaway #%d.", g.ID)
}

func done(e *handler.CommandEvent, format string, args ...any) error {
	_, err := e.UpdateInteractionResponse(discord.MessageUpdate{Embeds: app.Ptr(app.Success(format, args...).Embeds)})
	return err
}

func (m *Module) reroll(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	defer m.mu.Lock(*e.GuildID())()
	g, err := m.loadInGuild(e.Ctx, *e.GuildID(), int64(d.Int("giveaway")))
	if err != nil {
		return err
	}
	if g.Status != "ended" {
		return app.Errorf("That giveaway is still running.")
	}
	var kept []snowflake.ID
	n := g.Winners
	if u, ok := d.OptUser("replace"); ok {
		if !slices.Contains(g.WinnerIDs, u.ID) {
			return app.Errorf("%s didn't win that giveaway.", u.Mention())
		}
		kept = slices.DeleteFunc(slices.Clone(g.WinnerIDs), func(id snowflake.ID) bool { return id == u.ID })
		n = 1
	}
	fresh, err := m.draw(e.Ctx, g, n)
	if err != nil {
		return err
	}
	if len(fresh) == 0 {
		return app.Errorf("Nobody is left to pick: everyone who entered has already been drawn, or left the server.")
	}
	g.WinnerIDs = append(kept, fresh...)
	if err := m.saveResult(e.Ctx, g); err != nil {
		return err
	}
	if err := m.tell(e.Ctx, g, m.entryCount(e.Ctx, g.ID), "🔄 Reroll! ", fresh); err != nil {
		m.app.Logger.Warn("announce giveaway reroll", slog.Any("err", err), slog.Int64("giveaway", g.ID))
		return notPosted(g, fresh)
	}
	return done(e, "Rerolled giveaway #%d.", g.ID)
}

func (m *Module) autocomplete(status string) handler.AutocompleteHandler {
	return func(e *handler.AutocompleteEvent) error {
		rows, err := m.app.DB.QueryContext(e.Ctx,
			`SELECT id, prize FROM giveaways WHERE guild_id = ? AND status = ? ORDER BY id DESC`, int64(*e.GuildID()), status)
		if err != nil {
			return err
		}
		return app.NumberedChoices(e, rows, "giveaway")
	}
}
