// Package roles implements self-assignable role panels (buttons or a dropdown).
package roles

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
)

const maxOptions = 25 // 5 rows × 5 buttons, or one select menu

// staffPerms mark roles that must not be self-assignable.
const staffPerms = discord.PermissionAdministrator | discord.PermissionManageGuild | discord.PermissionManageRoles |
	discord.PermissionManageChannels | discord.PermissionManageMessages | discord.PermissionManageThreads |
	discord.PermissionManageWebhooks | discord.PermissionManageNicknames | discord.PermissionManageEvents |
	discord.PermissionKickMembers | discord.PermissionBanMembers | discord.PermissionModerateMembers |
	discord.PermissionMuteMembers | discord.PermissionDeafenMembers | discord.PermissionMoveMembers |
	discord.PermissionMentionEveryone | discord.PermissionViewAuditLog

type Module struct{ app *app.App }

func New(a *app.App) *Module { return &Module{app: a} }

func (m *Module) Name() string { return "roles" }

type panel struct {
	ID          int64
	GuildID     snowflake.ID
	ChannelID   snowflake.ID
	MessageID   snowflake.ID
	Title       string
	Description string
	Style       string
	Exclusive   bool
	Options     []option
}

type option struct {
	RoleID snowflake.ID
	Label  string
	Emoji  string
}

func (m *Module) Commands() []discord.ApplicationCommandCreate {
	panelOpt := discord.ApplicationCommandOptionInt{Name: "panel", Description: "Role panel", Required: true, Autocomplete: true}
	return []discord.ApplicationCommandCreate{
		discord.SlashCommandCreate{
			Name: "rolepanel", Description: "Panels where members pick their own roles",
			Contexts: app.GuildOnly, DefaultMemberPermissions: app.Perms(discord.PermissionManageRoles),
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionSubCommand{
					Name: "create", Description: "Post a new role panel in this channel",
					Options: []discord.ApplicationCommandOption{
						discord.ApplicationCommandOptionString{Name: "title", Description: "Panel title", Required: true, MaxLength: app.Ptr(100)},
						discord.ApplicationCommandOptionString{Name: "description", Description: "Panel text", MaxLength: app.Ptr(1000)},
						discord.ApplicationCommandOptionString{Name: "style", Description: "Buttons or a dropdown", Choices: []discord.ApplicationCommandOptionChoiceString{
							{Name: "Buttons", Value: "buttons"}, {Name: "Dropdown", Value: "dropdown"},
						}},
						discord.ApplicationCommandOptionBool{Name: "exclusive", Description: "Members can pick only one role from this panel"},
					},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "add", Description: "Add a role to a panel",
					Options: []discord.ApplicationCommandOption{
						panelOpt,
						discord.ApplicationCommandOptionRole{Name: "role", Description: "Role", Required: true},
						discord.ApplicationCommandOptionString{Name: "label", Description: "Label (default: role name)", MaxLength: app.Ptr(80)},
						discord.ApplicationCommandOptionString{Name: "emoji", Description: "Emoji"},
					},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "remove", Description: "Remove a role from a panel",
					Options: []discord.ApplicationCommandOption{panelOpt, discord.ApplicationCommandOptionRole{Name: "role", Description: "Role", Required: true}},
				},
				discord.ApplicationCommandOptionSubCommand{
					Name: "delete", Description: "Delete a panel and its message",
					Options: []discord.ApplicationCommandOption{panelOpt},
				},
			},
		},
	}
}

func (m *Module) Register(r handler.Router) {
	r.Route("/rolepanel", func(r handler.Router) {
		r.SlashCommand("/create", m.create)
		r.SlashCommand("/add", m.add)
		r.SlashCommand("/remove", m.remove)
		r.SlashCommand("/delete", m.delete)
		for _, sub := range []string{"/add", "/remove", "/delete"} {
			r.Autocomplete(sub, m.autocomplete)
		}
	})
	r.ButtonComponent("/role-toggle/{panel}/{role}", m.toggle)
	r.SelectMenuComponent("/role-select/{panel}", m.selectRoles)
	r.ButtonComponent("/role-choose/{panel}", m.choose)
}

// Listeners take deleted roles off the panels, also those deleted while the bot was offline. /rolepanel remove can't
// do it, because Discord no longer offers such a role to pick.
func (m *Module) Listeners() []bot.EventListener {
	prune := func(guildID snowflake.ID) {
		if err := m.prune(context.Background(), guildID); err != nil {
			m.app.Logger.Warn("take deleted roles off panels", slog.Any("err", err), slog.String("guild", guildID.String()))
		}
	}
	return []bot.EventListener{
		app.AsyncListener(m.app.Logger, func(e *events.RoleDelete) { prune(e.GuildID) }),
		app.AsyncListener(m.app.Logger, func(e *events.GuildReady) { prune(e.GuildID) }),
	}
}

func (m *Module) prune(ctx context.Context, guildID snowflake.ID) error {
	exists := func(role snowflake.ID) bool { _, ok := m.app.Client.Caches.Role(guildID, role); return ok }
	if !exists(guildID) { // not even @everyone: the roles aren't loaded
		return nil
	}
	rows, err := m.app.DB.QueryContext(ctx,
		`SELECT o.panel_id, o.role_id FROM role_panel_options o JOIN role_panels p ON p.id = o.panel_id WHERE p.guild_id = ?`, int64(guildID))
	if err != nil {
		return err
	}
	defer rows.Close()
	gone := map[int64][]int64{} // panel -> roles
	for rows.Next() {
		var panel, role int64
		if err := rows.Scan(&panel, &role); err != nil {
			return err
		}
		if !exists(snowflake.ID(role)) {
			gone[panel] = append(gone[panel], role)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var errs []error
	for id, roles := range gone {
		for _, role := range roles {
			if _, err := m.app.DB.ExecContext(ctx, `DELETE FROM role_panel_options WHERE panel_id = ? AND role_id = ?`, id, role); err != nil {
				return err
			}
		}
		p, err := m.load(ctx, guildID, id)
		if err == nil {
			err = m.refresh(p, 0)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// ---- storage ----

func (m *Module) load(ctx context.Context, guildID snowflake.ID, id int64) (*panel, error) {
	p := &panel{}
	var guild, channel, message int64
	err := m.app.DB.QueryRowContext(ctx,
		`SELECT id, guild_id, channel_id, message_id, title, description, style, exclusive FROM role_panels WHERE id = ? AND guild_id = ?`,
		id, int64(guildID)).Scan(&p.ID, &guild, &channel, &message, &p.Title, &p.Description, &p.Style, &p.Exclusive)
	if err == sql.ErrNoRows {
		return nil, app.Errorf("Role panel #%d not found.", id)
	}
	if err != nil {
		return nil, err
	}
	p.GuildID, p.ChannelID, p.MessageID = snowflake.ID(guild), snowflake.ID(channel), snowflake.ID(message)
	rows, err := m.app.DB.QueryContext(ctx, `SELECT role_id, label, emoji FROM role_panel_options WHERE panel_id = ? ORDER BY position`, p.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var o option
		var role int64
		if err := rows.Scan(&role, &o.Label, &o.Emoji); err != nil {
			return nil, err
		}
		o.RoleID = snowflake.ID(role)
		p.Options = append(p.Options, o)
	}
	return p, rows.Err()
}

// private reports that members choose in a menu only they see. A menu in the panel itself can't show which roles
// a member has, and would take away all they don't pick again.
func (p *panel) private() bool { return p.Style == "dropdown" && !p.Exclusive }

func (p *panel) message() (discord.Embed, []discord.LayoutComponent) {
	desc := p.Description
	if len(p.Options) == 0 {
		desc += "\n\n*No roles yet. Add some with `/rolepanel add`.*"
	} else if p.Exclusive {
		desc += "\n\n*You can pick one role from this panel.*"
	}
	embed := discord.Embed{Title: p.Title, Description: strings.TrimSpace(desc), Color: app.ColorInfo,
		Footer: &discord.EmbedFooter{Text: fmt.Sprintf("Role panel #%d", p.ID)}}
	if len(p.Options) == 0 {
		return embed, nil
	}
	if p.private() {
		return embed, []discord.LayoutComponent{discord.NewActionRow(discord.NewPrimaryButton("Choose your roles", fmt.Sprintf("/role-choose/%d", p.ID)))}
	}
	if p.Style == "dropdown" {
		return embed, []discord.LayoutComponent{discord.NewActionRow(p.menu(nil))}
	}
	var rows []discord.LayoutComponent
	var row []discord.ActionRowSubComponent
	for _, o := range p.Options {
		b := discord.NewSecondaryButton(o.Label, fmt.Sprintf("/role-toggle/%d/%d", p.ID, o.RoleID))
		if e, ok := app.ParseEmoji(o.Emoji); ok {
			b = b.WithEmoji(*e)
		}
		row = append(row, b)
		if len(row) == 5 {
			rows = append(rows, discord.NewActionRow(row...))
			row = nil
		}
	}
	if len(row) > 0 {
		rows = append(rows, discord.NewActionRow(row...))
	}
	return embed, rows
}

// menu lists the panel's roles, with has already selected.
func (p *panel) menu(has []snowflake.ID) discord.StringSelectMenuComponent {
	opts := make([]discord.StringSelectMenuOption, len(p.Options))
	for i, o := range p.Options {
		opts[i] = discord.NewStringSelectMenuOption(o.Label, o.RoleID.String())
		if e, ok := app.ParseEmoji(o.Emoji); ok {
			opts[i] = opts[i].WithEmoji(*e)
		}
		opts[i] = opts[i].WithDefault(slices.Contains(has, o.RoleID))
	}
	maxValues := len(opts)
	if p.Exclusive {
		maxValues = 1
	}
	return discord.NewStringSelectMenu(fmt.Sprintf("/role-select/%d", p.ID), "Choose your roles…", opts...).
		WithMinValues(0).WithMaxValues(maxValues)
}

// refresh re-renders the panel message after a change. Discord refuses all of it if one emoji was deleted since, so
// then those are left out, except for the role being added: whoever adds it can pick another emoji.
func (m *Module) refresh(p *panel, adding snowflake.ID) error {
	_, components := p.message()
	err := m.update(p, components)
	if !app.IsInvalid(err) {
		return err
	}
	emojis, listErr := m.app.Client.Rest.GetEmojis(p.GuildID)
	if listErr != nil {
		return err
	}
	shown := *p
	shown.Options = slices.Clone(p.Options)
	for i, o := range shown.Options {
		e, ok := app.ParseEmoji(o.Emoji)
		if ok && e.ID != 0 && o.RoleID != adding && !slices.ContainsFunc(emojis, func(x discord.Emoji) bool { return x.ID == e.ID }) {
			shown.Options[i].Emoji = ""
		}
	}
	_, components = shown.message()
	return m.update(p, components)
}

func (m *Module) update(p *panel, components []discord.LayoutComponent) error {
	embed, _ := p.message()
	_, err := m.app.Client.Rest.UpdateMessage(p.ChannelID, p.MessageID, discord.MessageUpdate{
		Embeds: &[]discord.Embed{embed}, Components: &components,
	})
	if app.IsNotFound(err) {
		return app.Errorf("The panel's message was deleted. Delete the panel with `/rolepanel delete` and create a new one.")
	}
	return err
}

// ---- commands ----

func (m *Module) create(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	p := &panel{GuildID: *e.GuildID(), ChannelID: e.Channel().ID(), Title: d.String("title"),
		Description: d.String("description"), Style: "buttons", Exclusive: d.Bool("exclusive")}
	if s, ok := d.OptString("style"); ok {
		p.Style = s
	}
	res, err := m.app.DB.ExecContext(e.Ctx,
		`INSERT INTO role_panels (guild_id, channel_id, title, description, style, exclusive) VALUES (?, ?, ?, ?, ?, ?)`,
		int64(p.GuildID), int64(p.ChannelID), p.Title, p.Description, p.Style, p.Exclusive)
	if err != nil {
		return err
	}
	p.ID, _ = res.LastInsertId()
	embed, components := p.message()
	msg, err := e.Client().Rest.CreateMessage(p.ChannelID, discord.MessageCreate{Embeds: []discord.Embed{embed}, Components: components})
	if err != nil {
		_, _ = m.app.DB.ExecContext(e.Ctx, `DELETE FROM role_panels WHERE id = ?`, p.ID)
		return fmt.Errorf("post panel: %w", err)
	}
	if _, err := m.app.DB.ExecContext(e.Ctx, `UPDATE role_panels SET message_id = ? WHERE id = ?`, int64(msg.ID), p.ID); err != nil {
		_ = e.Client().Rest.DeleteMessage(p.ChannelID, msg.ID)
		_, _ = m.app.DB.ExecContext(e.Ctx, `DELETE FROM role_panels WHERE id = ?`, p.ID)
		return err
	}
	return e.CreateMessage(app.Success("Created role panel **#%d**. Add roles with `/rolepanel add`.", p.ID))
}

func (m *Module) add(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	p, err := m.load(e.Ctx, *e.GuildID(), int64(d.Int("panel")))
	if err != nil {
		return err
	}
	role := d.Role("role")
	if err := app.CheckGrantable(e.Client(), *e.GuildID(), e.Member().Member, role.ID); err != nil {
		return err
	}
	if err := checkSelfAssignable(e.Client(), *e.GuildID(), role.ID); err != nil {
		return err
	}
	i := slices.IndexFunc(p.Options, func(o option) bool { return o.RoleID == role.ID })
	if i < 0 && len(p.Options) >= maxOptions {
		return app.Errorf("A panel can hold at most %d roles.", maxOptions)
	}
	label := strings.TrimSpace(d.String("label"))
	if label == "" {
		label = role.Name
	}
	emoji := strings.TrimSpace(d.String("emoji"))
	if emoji != "" {
		if _, ok := app.ParseEmoji(emoji); !ok {
			return app.Errorf("That doesn't look like a single emoji.")
		}
	}
	if i < 0 {
		p.Options = append(p.Options, option{RoleID: role.ID})
		i = len(p.Options) - 1
	}
	p.Options[i].Label, p.Options[i].Emoji = label, emoji
	if p.private() && emoji != "" {
		// The panel is only a button, so show the new option for a moment to let Discord check its emoji.
		check := *p
		check.Options = p.Options[i : i+1]
		if err := m.update(p, []discord.LayoutComponent{discord.NewActionRow(check.menu(nil))}); err != nil {
			return err
		}
	}
	// Update the message before saving: if Discord refuses it (say, an emoji the bot can't use), a saved
	// option would make every later change to this panel fail too.
	if err := m.refresh(p, role.ID); err != nil {
		return err
	}
	if _, err := m.app.DB.ExecContext(e.Ctx,
		`INSERT INTO role_panel_options (panel_id, role_id, label, emoji, position)
		 VALUES (?1, ?2, ?3, ?4, (SELECT COALESCE(MAX(position), -1) + 1 FROM role_panel_options WHERE panel_id = ?1))
		 ON CONFLICT (panel_id, role_id) DO UPDATE SET label = excluded.label, emoji = excluded.emoji`,
		p.ID, int64(role.ID), label, emoji); err != nil {
		return err
	}
	return e.CreateMessage(app.Success("Added %s to panel #%d.", role.Mention(), p.ID))
}

func (m *Module) remove(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	p, err := m.load(e.Ctx, *e.GuildID(), int64(d.Int("panel")))
	if err != nil {
		return err
	}
	role := d.Role("role")
	res, err := m.app.DB.ExecContext(e.Ctx, `DELETE FROM role_panel_options WHERE panel_id = ? AND role_id = ?`, p.ID, int64(role.ID))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return app.Errorf("%s isn't on that panel.", role.Mention())
	}
	if p, err = m.load(e.Ctx, *e.GuildID(), p.ID); err != nil {
		return err
	}
	if err := m.refresh(p, 0); err != nil {
		return err
	}
	return e.CreateMessage(app.Success("Removed %s from panel #%d.", role.Mention(), p.ID))
}

func (m *Module) delete(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	p, err := m.load(e.Ctx, *e.GuildID(), int64(d.Int("panel")))
	if err != nil {
		return err
	}
	if p.MessageID != 0 {
		if err := e.Client().Rest.DeleteMessage(p.ChannelID, p.MessageID); err != nil && !app.IsNotFound(err) {
			return fmt.Errorf("delete panel message: %w", err)
		}
	}
	if _, err := m.app.DB.ExecContext(e.Ctx, `DELETE FROM role_panels WHERE id = ?`, p.ID); err != nil {
		return err
	}
	return e.CreateMessage(app.Success("Deleted role panel #%d.", p.ID))
}

func (m *Module) autocomplete(e *handler.AutocompleteEvent) error {
	rows, err := m.app.DB.QueryContext(e.Ctx, `SELECT id, title FROM role_panels WHERE guild_id = ? ORDER BY id DESC`, int64(*e.GuildID()))
	if err != nil {
		return err
	}
	return app.NumberedChoices(e, rows, "panel")
}

// checkSelfAssignable is asked again on every click, because a role can get more permissions after it was added to a panel.
func checkSelfAssignable(c *bot.Client, guildID, roleID snowflake.ID) error {
	if err := app.CheckAssignable(c, guildID, roleID); err != nil {
		return err
	}
	if role, _ := c.Caches.Role(guildID, roleID); role.Permissions&staffPerms != 0 {
		return app.Errorf("For safety, roles with moderation or admin permissions can't be self-assignable.")
	}
	return nil
}

// ---- interactions ----

// answer replies to a deferred interaction. Changing many roles takes longer than the 3 seconds Discord waits.
func answer(e *handler.ComponentEvent, format string, args ...any) error {
	_, err := e.UpdateInteractionResponse(discord.MessageUpdate{Content: app.Ptr(fmt.Sprintf(format, args...)), AllowedMentions: &discord.AllowedMentions{}})
	return err
}

func (m *Module) toggle(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	panelID, _ := strconv.ParseInt(e.Vars["panel"], 10, 64)
	roleID, err := snowflake.Parse(e.Vars["role"])
	if err != nil {
		return nil
	}
	p, err := m.load(e.Ctx, *e.GuildID(), panelID)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(p.Options, func(o option) bool { return o.RoleID == roleID }) {
		return app.Errorf("That role is no longer on this panel.")
	}
	if err := checkSelfAssignable(e.Client(), *e.GuildID(), roleID); err != nil {
		return err
	}
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	guildID, userID := *e.GuildID(), e.User().ID
	reason := rest.WithReason(fmt.Sprintf("Role panel #%d", p.ID))
	if slices.Contains(e.Member().RoleIDs, roleID) {
		if err := e.Client().Rest.RemoveMemberRole(guildID, userID, roleID, reason); err != nil {
			return roleError(err)
		}
		return answer(e, "Removed %s.", discord.RoleMention(roleID))
	}
	// The new role first: if it fails, they keep the one they have.
	if err := e.Client().Rest.AddMemberRole(guildID, userID, roleID, reason); err != nil {
		return roleError(err)
	}
	var kept []string
	if p.Exclusive {
		for _, o := range p.Options {
			if o.RoleID != roleID && slices.Contains(e.Member().RoleIDs, o.RoleID) {
				if err := e.Client().Rest.RemoveMemberRole(guildID, userID, o.RoleID, reason); err != nil && !app.IsNotFound(err) {
					m.app.Logger.Warn("remove the other role of a panel", slog.Any("err", err), slog.String("guild", guildID.String()), slog.Int64("panel", p.ID))
					kept = append(kept, discord.RoleMention(o.RoleID))
				}
			}
		}
	}
	if len(kept) > 0 {
		return answer(e, "Gave you %s, but I couldn't take away %s. Please tell a moderator.", discord.RoleMention(roleID), strings.Join(kept, ", "))
	}
	return answer(e, "Gave you %s.", discord.RoleMention(roleID))
}

// choose shows a member the panel's roles privately, with the ones they have selected.
func (m *Module) choose(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	id, _ := strconv.ParseInt(e.Vars["panel"], 10, 64)
	p, err := m.load(e.Ctx, *e.GuildID(), id)
	if err != nil {
		return err
	}
	if len(p.Options) == 0 {
		return app.Errorf("This panel has no roles any more.")
	}
	return m.offer(e, p)
}

func (m *Module) offer(e *handler.ComponentEvent, p *panel) error {
	send := func() error {
		return e.CreateMessage(discord.MessageCreate{
			Content:    "Select the roles you want. Ones you unselect are removed.",
			Components: []discord.LayoutComponent{discord.NewActionRow(p.menu(e.Member().RoleIDs))},
			Flags:      discord.MessageFlagEphemeral,
		})
	}
	err := send()
	if app.IsInvalid(err) { // an emoji was deleted, or is from a server the bot isn't in
		for i := range p.Options {
			p.Options[i].Emoji = ""
		}
		err = send()
	}
	return err
}

func (m *Module) selectRoles(d discord.SelectMenuInteractionData, e *handler.ComponentEvent) error {
	sel, ok := d.(discord.StringSelectMenuInteractionData)
	if !ok {
		return nil
	}
	panelID, _ := strconv.ParseInt(e.Vars["panel"], 10, 64)
	p, err := m.load(e.Ctx, *e.GuildID(), panelID)
	if err != nil {
		return err
	}
	if !p.Exclusive && !e.Message.Flags.Has(discord.MessageFlagEphemeral) {
		// A panel from before choosing was private: bring it up to date, and ask again with the current roles selected.
		if err := m.offer(e, p); err != nil {
			return err
		}
		return m.refresh(p, 0)
	}
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	chosen := map[snowflake.ID]bool{}
	for _, v := range sel.Values {
		if id, err := snowflake.Parse(v); err == nil {
			chosen[id] = true
		}
	}
	guildID, userID := *e.GuildID(), e.User().ID
	reason := rest.WithReason(fmt.Sprintf("Role panel #%d", p.ID))
	// The new roles first: if that fails, they keep the ones they have.
	slices.SortStableFunc(p.Options, func(a, b option) int {
		switch {
		case chosen[a.RoleID] == chosen[b.RoleID]:
			return 0
		case chosen[a.RoleID]:
			return -1
		}
		return 1
	})
	var added, removed, refused []string
	for _, o := range p.Options {
		has := slices.Contains(e.Member().RoleIDs, o.RoleID)
		switch {
		case chosen[o.RoleID] && !has:
			if err := checkSelfAssignable(e.Client(), guildID, o.RoleID); err != nil {
				if p.Exclusive { // they keep the one they have
					return err
				}
				refused = append(refused, discord.RoleMention(o.RoleID))
				continue
			}
			if err := e.Client().Rest.AddMemberRole(guildID, userID, o.RoleID, reason); err != nil {
				return roleError(err)
			}
			added = append(added, discord.RoleMention(o.RoleID))
		case !chosen[o.RoleID] && has:
			if err := e.Client().Rest.RemoveMemberRole(guildID, userID, o.RoleID, reason); err != nil {
				return roleError(err)
			}
			removed = append(removed, discord.RoleMention(o.RoleID))
		}
	}
	msg := "No changes."
	if len(added)+len(removed)+len(refused) > 0 {
		var parts []string
		if len(added) > 0 {
			parts = append(parts, "Added "+strings.Join(added, ", "))
		}
		if len(removed) > 0 {
			parts = append(parts, "Removed "+strings.Join(removed, ", "))
		}
		if len(refused) > 0 {
			parts = append(parts, "I can't give out "+strings.Join(refused, ", ")+" right now, please tell a moderator")
		}
		msg = strings.Join(parts, ". ") + "."
	}
	return answer(e, "%s", msg)
}

// roleError turns a missing-permission failure into a message members can act on.
func roleError(err error) error {
	if app.IsForbidden(err) {
		return app.Errorf("I don't have permission to change your roles right now. Please let a moderator know (I need **Manage Roles**).")
	}
	return err
}
