// Package tickets opens private support threads from a panel button and archives them with a transcript.
package tickets

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
)

const maxTranscriptMessages = 2000

type Module struct {
	app    *app.App
	openMu app.GuildLocks // one at a time, so a double click can't open two tickets
}

func New(a *app.App) *Module { return &Module{app: a} }

func (m *Module) Name() string { return "tickets" }

func (m *Module) Commands() []discord.ApplicationCommandCreate {
	return []discord.ApplicationCommandCreate{
		discord.SlashCommandCreate{
			Name: "ticket", Description: "Private support threads with the server's team", Contexts: app.GuildOnly,
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionSubCommand{Name: "panel", Description: "Post an 'open ticket' button here (needs Manage Server)",
					Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionString{Name: "message", Description: "Panel text", MaxLength: app.Ptr(1500)}}},
				discord.ApplicationCommandOptionSubCommand{Name: "close", Description: "Close this ticket",
					Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionString{Name: "reason", Description: "Reason", MaxLength: app.Ptr(300)}}},
				discord.ApplicationCommandOptionSubCommand{Name: "reopen", Description: "Reopen a closed ticket (support staff)",
					Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionInt{Name: "ticket", Description: "Its number, from the ticket or the log channel", MinValue: app.Ptr(1), Required: true}}},
				discord.ApplicationCommandOptionSubCommand{Name: "add", Description: "Add someone to this ticket",
					Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionUser{Name: "user", Description: "Member", Required: true}}},
			},
		},
	}
}

func (m *Module) Register(r handler.Router) {
	r.Route("/ticket", func(r handler.Router) {
		r.SlashCommand("/panel", m.panel)
		r.SlashCommand("/close", m.closeCmd)
		r.SlashCommand("/reopen", m.reopen)
		r.SlashCommand("/add", m.add)
	})
	r.ButtonComponent("/ticket-open", m.open)
	r.ButtonComponent("/ticket-close/{id}", m.closeButton)
}

type ticket struct {
	ID       int64
	GuildID  snowflake.ID
	ThreadID snowflake.ID
	OpenerID snowflake.ID
	Status   string
}

func (m *Module) byThread(ctx context.Context, threadID snowflake.ID) (*ticket, error) {
	return m.query(ctx, `WHERE thread_id = ?`, int64(threadID))
}

func (m *Module) query(ctx context.Context, where string, args ...any) (*ticket, error) {
	t := &ticket{}
	var guild, thread, opener int64
	err := m.app.DB.QueryRowContext(ctx, `SELECT id, guild_id, thread_id, opener_id, status FROM tickets `+where, args...).
		Scan(&t.ID, &guild, &thread, &opener, &t.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t.GuildID, t.ThreadID, t.OpenerID = snowflake.ID(guild), snowflake.ID(thread), snowflake.ID(opener)
	return t, nil
}

func (m *Module) panel(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if !e.Member().Permissions.Has(discord.PermissionManageGuild) {
		return app.Errorf("You need **Manage Server** to post a ticket panel.")
	}
	cfg, err := m.app.Settings.Get(e.Ctx, *e.GuildID())
	if err != nil {
		return err
	}
	if cfg.TicketSupportRole == 0 {
		return app.Errorf("Set a support role first with `/config tickets`.")
	}
	const need = discord.PermissionCreatePrivateThreads | discord.PermissionSendMessagesInThreads | discord.PermissionManageThreads
	if p := e.AppPermissions(); p != nil && !p.Has(need) {
		return app.Errorf("Tickets are private threads in this channel. For those I still need: **%s**.", need.Remove(*p))
	}
	text := strings.TrimSpace(d.String("message"))
	if text == "" {
		text = "Need help? Click the button below to open a private ticket with the support team."
	}
	if _, err := e.Client().Rest.CreateMessage(e.Channel().ID(), discord.MessageCreate{
		Embeds:     []discord.Embed{{Title: "🎫 Support", Description: text, Color: app.ColorInfo}},
		Components: []discord.LayoutComponent{discord.NewActionRow(discord.NewPrimaryButton("Open a ticket", "/ticket-open"))},
	}); err != nil {
		return fmt.Errorf("post panel: %w", err)
	}
	role, ok := e.Client().Caches.Role(*e.GuildID(), cfg.TicketSupportRole)
	if p := e.AppPermissions(); ok && !role.Mentionable && p != nil && !p.Has(discord.PermissionMentionEveryone) {
		return e.CreateMessage(app.Success("Ticket panel posted.\n\n⚠️ I can't ping %s, so they won't be added to tickets. Allow anyone to mention that role "+
			"(Server Settings → Roles), or give me **Mention Everyone**.", role.Mention()))
	}
	return e.CreateMessage(app.Success("Ticket panel posted."))
}

func (m *Module) open(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	guildID, user := *e.GuildID(), e.User()
	cfg, err := m.app.Settings.Get(e.Ctx, guildID)
	if err != nil {
		return err
	}
	if cfg.TicketSupportRole == 0 {
		return app.Errorf("Tickets aren't configured right now.")
	}
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	defer m.openMu.Lock(guildID)()
	if existing, err := m.query(e.Ctx, `WHERE guild_id = ? AND opener_id = ? AND status = 'open'`, int64(guildID), int64(user.ID)); err != nil {
		return err
	} else if existing != nil {
		if ch, err := e.Client().Rest.GetChannel(existing.ThreadID); !app.IsNotFound(err) {
			// Leaving the server took them out of the thread, so bring back those who returned.
			if t, ok := ch.(discord.GuildThread); ok && t.ThreadMetadata.Archived { // nobody can be added to an archived thread
				_, _ = e.Client().Rest.UpdateChannel(existing.ThreadID, discord.GuildThreadUpdate{Archived: app.Ptr(false)})
			}
			_ = e.Client().Rest.AddThreadMember(existing.ThreadID, user.ID)
			return app.Errorf("You already have an open ticket: %s", discord.ChannelMention(existing.ThreadID))
		}
		// Someone deleted the thread, which would otherwise lock this member out of tickets for good.
		if _, err := m.app.DB.ExecContext(e.Ctx, `UPDATE tickets SET status = 'closed', closed_at = ? WHERE id = ?`, time.Now().Unix(), existing.ID); err != nil {
			return err
		}
	}
	thread, err := e.Client().Rest.CreateThread(e.Channel().ID(), discord.GuildPrivateThreadCreate{
		Name:                "ticket-" + strings.ToLower(user.Username),
		AutoArchiveDuration: discord.AutoArchiveDuration1w,
		Invitable:           app.Ptr(false),
	})
	if err != nil {
		if app.IsForbidden(err) {
			return app.Errorf("I need **Create Private Threads** and **Send Messages in Threads** permissions here.")
		}
		return fmt.Errorf("create thread: %w", err)
	}
	res, err := m.app.DB.ExecContext(e.Ctx, `INSERT INTO tickets (guild_id, thread_id, opener_id, created_at) VALUES (?, ?, ?, ?)`,
		int64(guildID), int64(thread.ID()), int64(user.ID), time.Now().Unix())
	if err != nil {
		_ = e.Client().Rest.DeleteChannel(thread.ID())
		return err
	}
	id, _ := res.LastInsertId()
	addErr := e.Client().Rest.AddThreadMember(thread.ID(), user.ID)
	if addErr != nil {
		m.app.Logger.Warn("add member to their ticket", slog.Any("err", addErr), slog.String("guild", guildID.String()), slog.Int64("ticket", id))
	}
	// Mentioning the support role in a private thread adds its members.
	if _, err := e.Client().Rest.CreateMessage(thread.ID(), discord.MessageCreate{
		Content: fmt.Sprintf("%s %s", user.Mention(), discord.RoleMention(cfg.TicketSupportRole)),
		Embeds: []discord.Embed{{
			Title:       fmt.Sprintf("Ticket #%d", id),
			Description: "Thanks for reaching out! Describe your issue and the support team will be with you shortly.",
			Color:       app.ColorInfo,
		}},
		Components:      []discord.LayoutComponent{discord.NewActionRow(discord.NewDangerButton("Close ticket", fmt.Sprintf("/ticket-close/%d", id)))},
		AllowedMentions: &discord.AllowedMentions{Users: []snowflake.ID{user.ID}, Roles: []snowflake.ID{cfg.TicketSupportRole}},
	}); err != nil {
		// Without this message the support team isn't in the thread, and the member couldn't open another ticket.
		if _, dbErr := m.app.DB.ExecContext(e.Ctx, `DELETE FROM tickets WHERE id = ?`, id); dbErr != nil {
			return dbErr
		}
		_ = e.Client().Rest.DeleteChannel(thread.ID())
		return fmt.Errorf("post ticket intro: %w", err)
	}
	msg := "🎫 Your ticket is open: " + discord.ChannelMention(thread.ID())
	if addErr != nil { // the mention above may still have added them
		msg += fmt.Sprintf("\nIf you can't see it, ask a moderator to add you to ticket #%d. I may need the **Manage Threads** permission.", id)
	}
	_, err = e.UpdateInteractionResponse(discord.MessageUpdate{Content: &msg})
	return err
}

// canClose: the opener, support staff, or anyone with Manage Threads.
func canClose(t *ticket, member *discord.ResolvedMember, supportRole snowflake.ID) bool {
	return member.User.ID == t.OpenerID || isStaff(member, supportRole)
}

func isStaff(member *discord.ResolvedMember, supportRole snowflake.ID) bool {
	return slices.Contains(member.RoleIDs, supportRole) || member.Permissions.Has(discord.PermissionManageThreads)
}

func (m *Module) closeCmd(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	t, err := m.byThread(e.Ctx, e.Channel().ID())
	if err != nil {
		return err
	}
	if t == nil || t.Status != "open" {
		return app.Errorf("Use this inside an open ticket thread.")
	}
	return m.close(e.Ctx, e, t, d.String("reason"))
}

func (m *Module) closeButton(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	id, _ := strconv.ParseInt(e.Vars["id"], 10, 64)
	t, err := m.query(e.Ctx, `WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if t == nil || t.Status != "open" {
		return app.Errorf("This ticket is already closed.")
	}
	return m.close(e.Ctx, e, t, "")
}

// responder is the subset of command/component events that close needs.
type responder interface {
	Member() *discord.ResolvedMember
	User() discord.User
	ApplicationID() snowflake.ID
	Token() string
	AppPermissions() *discord.Permissions
	DeferCreateMessage(ephemeral bool, opts ...rest.RequestOpt) error
}

func (m *Module) close(ctx context.Context, e responder, t *ticket, reason string) error {
	cfg, err := m.app.Settings.Get(ctx, t.GuildID)
	if err != nil {
		return err
	}
	if !canClose(t, e.Member(), cfg.TicketSupportRole) {
		return app.Errorf("Only the ticket opener or support staff can close this ticket.")
	}
	// Checked first, or the ticket would count as closed while its thread stays open.
	if p := e.AppPermissions(); p != nil && !p.Has(discord.PermissionManageThreads) {
		return app.Errorf("I need the **Manage Threads** permission to close tickets.")
	}
	if err := e.DeferCreateMessage(false); err != nil {
		return err
	}
	res, err := m.app.DB.ExecContext(ctx, `UPDATE tickets SET status = 'closed', closed_at = ? WHERE id = ? AND status = 'open'`, time.Now().Unix(), t.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 { // someone else closed it at the same moment
		return app.Errorf("This ticket is already closed.")
	}
	text := "🔒 Ticket closed by " + e.User().Mention()
	if reason != "" {
		text += ": " + reason
	}
	// Before archiving: messages in an archived thread can't be edited.
	if _, err := m.app.Client.Rest.UpdateInteractionResponse(e.ApplicationID(), e.Token(), discord.MessageUpdate{
		Content: &text, AllowedMentions: &discord.AllowedMentions{},
	}); err != nil {
		m.app.Logger.Warn("announce closed ticket", slog.Any("err", err), slog.Int64("ticket", t.ID))
	}
	if _, err := m.app.Client.Rest.UpdateChannel(t.ThreadID, discord.GuildThreadUpdate{Archived: app.Ptr(true), Locked: app.Ptr(true)}); err != nil {
		m.app.Logger.Warn("archive ticket", slog.Any("err", err), slog.Int64("ticket", t.ID))
		if _, err := m.app.DB.ExecContext(ctx, `UPDATE tickets SET status = 'open', closed_at = NULL WHERE id = ?`, t.ID); err != nil {
			return err
		}
		return app.Errorf("Discord didn't let me close this thread, so the ticket is still open. Please try again.")
	}
	if cfg.TicketLogChannel != 0 {
		m.log(cfg.TicketLogChannel, t, e.User(), reason)
	}
	return nil
}

// log records a closed ticket in the log channel, with its transcript.
func (m *Module) log(channelID snowflake.ID, t *ticket, closedBy discord.User, reason string) {
	msg := discord.MessageCreate{AllowedMentions: &discord.AllowedMentions{}}
	desc := fmt.Sprintf("Opened by %s · closed by %s", discord.UserMention(t.OpenerID), closedBy.Mention())
	if transcript, count, err := m.transcript(t.ThreadID); err != nil {
		m.app.Logger.Warn("ticket transcript", slog.Any("err", err), slog.Int64("ticket", t.ID))
		desc += "\n⚠️ I couldn't read its messages, so there's no transcript. They're still in " + discord.ChannelMention(t.ThreadID) + "."
	} else {
		desc += fmt.Sprintf(" · %d messages", count)
		msg.Files = []*discord.File{discord.NewFile(fmt.Sprintf("ticket-%d.txt", t.ID), "", bytes.NewReader(transcript))}
	}
	if reason != "" {
		desc += "\nReason: " + reason
	}
	msg.Embeds = []discord.Embed{{Title: fmt.Sprintf("Ticket #%d closed", t.ID), Description: desc, Color: app.ColorWarn}}
	if _, err := m.app.Client.Rest.CreateMessage(channelID, msg); err != nil {
		m.app.Logger.Warn("post ticket transcript", slog.Any("err", err), slog.Int64("ticket", t.ID))
	}
}

func (m *Module) reopen(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	guildID := *e.GuildID()
	cfg, err := m.app.Settings.Get(e.Ctx, guildID)
	if err != nil {
		return err
	}
	if !isStaff(e.Member(), cfg.TicketSupportRole) {
		return app.Errorf("Only support staff can reopen tickets.")
	}
	defer m.openMu.Lock(guildID)()
	t, err := m.query(e.Ctx, `WHERE id = ? AND guild_id = ?`, d.Int("ticket"), int64(guildID))
	if err != nil {
		return err
	}
	if t == nil {
		return app.Errorf("Ticket #%d not found.", d.Int("ticket"))
	}
	if t.Status == "open" {
		return app.Errorf("That ticket is open: %s", discord.ChannelMention(t.ThreadID))
	}
	if other, err := m.query(e.Ctx, `WHERE guild_id = ? AND opener_id = ? AND status = 'open'`, int64(guildID), int64(t.OpenerID)); err != nil {
		return err
	} else if other != nil {
		return app.Errorf("%s has another open ticket: %s", discord.UserMention(t.OpenerID), discord.ChannelMention(other.ThreadID))
	}
	if _, err := e.Client().Rest.UpdateChannel(t.ThreadID, discord.GuildThreadUpdate{Archived: app.Ptr(false), Locked: app.Ptr(false)}); app.IsNotFound(err) {
		return app.Errorf("That ticket's thread was deleted, so it can't be reopened.")
	} else if err != nil {
		return fmt.Errorf("unarchive thread: %w", err)
	}
	if _, err := m.app.DB.ExecContext(e.Ctx, `UPDATE tickets SET status = 'open', closed_at = NULL WHERE id = ?`, t.ID); err != nil {
		return err
	}
	if _, err := e.Client().Rest.CreateMessage(t.ThreadID, discord.MessageCreate{
		Content:         fmt.Sprintf("🔓 %s, %s reopened this ticket.", discord.UserMention(t.OpenerID), e.User().Mention()),
		AllowedMentions: &discord.AllowedMentions{Users: []snowflake.ID{t.OpenerID}},
	}); err != nil {
		m.app.Logger.Warn("announce reopened ticket", slog.Any("err", err), slog.Int64("ticket", t.ID))
	}
	return e.CreateMessage(app.Success("Reopened ticket #%d: %s", t.ID, discord.ChannelMention(t.ThreadID)))
}

// transcript renders the thread's messages oldest-first as plain text.
func (m *Module) transcript(threadID snowflake.ID) ([]byte, int, error) {
	var all []discord.Message
	before := snowflake.ID(0)
	for len(all) < maxTranscriptMessages {
		batch, err := m.app.Client.Rest.GetMessages(threadID, 0, before, 0, 100)
		if err != nil {
			return nil, 0, err
		}
		if len(batch) == 0 {
			break
		}
		all = append(all, batch...)
		before = batch[len(batch)-1].ID
	}
	slices.Reverse(all)
	var b bytes.Buffer
	for _, msg := range all {
		fmt.Fprintf(&b, "[%s] %s: %s", msg.CreatedAt.UTC().Format("2006-01-02 15:04:05"), msg.Author.Username, msg.Content)
		for _, emb := range msg.Embeds {
			if emb.Title != "" || emb.Description != "" {
				fmt.Fprintf(&b, " [embed: %s %s]", emb.Title, emb.Description)
			}
		}
		for _, a := range msg.Attachments {
			fmt.Fprintf(&b, " [attachment: %s]", a.URL)
		}
		b.WriteByte('\n')
	}
	return b.Bytes(), len(all), nil
}

func (m *Module) add(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	t, err := m.byThread(e.Ctx, e.Channel().ID())
	if err != nil {
		return err
	}
	if t == nil || t.Status != "open" {
		return app.Errorf("Use this inside an open ticket thread.")
	}
	cfg, err := m.app.Settings.Get(e.Ctx, t.GuildID)
	if err != nil {
		return err
	}
	if !canClose(t, e.Member(), cfg.TicketSupportRole) {
		return app.Errorf("Only the ticket opener or support staff can add people.")
	}
	user := d.User("user")
	if err := e.Client().Rest.AddThreadMember(t.ThreadID, user.ID); err != nil {
		return fmt.Errorf("add thread member: %w", err)
	}
	return e.CreateMessage(discord.MessageCreate{Content: "➕ Added " + user.Mention() + " to the ticket."})
}
