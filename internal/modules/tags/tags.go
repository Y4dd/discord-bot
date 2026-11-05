// Package tags stores reusable text snippets per server.
package tags

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"

	"github.com/amjadw/discord-bot/internal/app"
)

var validName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

type Module struct{ app *app.App }

func New(a *app.App) *Module { return &Module{app: a} }

func (m *Module) Name() string { return "tags" }

func (m *Module) Commands() []discord.ApplicationCommandCreate {
	nameOpt := discord.ApplicationCommandOptionString{Name: "name", Description: "Tag name", Required: true, Autocomplete: true}
	return []discord.ApplicationCommandCreate{
		discord.SlashCommandCreate{
			Name: "tag", Description: "Saved text snippets", Contexts: app.GuildOnly,
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionSubCommand{Name: "get", Description: "Post a tag", Options: []discord.ApplicationCommandOption{
					nameOpt, discord.ApplicationCommandOptionUser{Name: "mention", Description: "Mention someone with it"}}},
				discord.ApplicationCommandOptionSubCommand{Name: "create", Description: "Create a tag", Options: []discord.ApplicationCommandOption{
					discord.ApplicationCommandOptionString{Name: "name", Description: "Lowercase letters, digits, - and _", Required: true, MaxLength: app.Ptr(32)},
					discord.ApplicationCommandOptionString{Name: "content", Description: "Tag text", Required: true, MaxLength: app.Ptr(2000)}}},
				discord.ApplicationCommandOptionSubCommand{Name: "edit", Description: "Edit your tag", Options: []discord.ApplicationCommandOption{
					nameOpt, discord.ApplicationCommandOptionString{Name: "content", Description: "New text", Required: true, MaxLength: app.Ptr(2000)}}},
				discord.ApplicationCommandOptionSubCommand{Name: "delete", Description: "Delete your tag", Options: []discord.ApplicationCommandOption{nameOpt}},
				discord.ApplicationCommandOptionSubCommand{Name: "list", Description: "List all tags"},
			},
		},
	}
}

func (m *Module) Register(r handler.Router) {
	r.Route("/tag", func(r handler.Router) {
		r.SlashCommand("/get", m.get)
		r.SlashCommand("/create", m.create)
		r.SlashCommand("/edit", m.edit)
		r.SlashCommand("/delete", m.delete)
		r.SlashCommand("/list", m.list)
		for _, sub := range []string{"/get", "/edit", "/delete"} {
			r.Autocomplete(sub, m.autocomplete)
		}
	})
}

func normalize(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

type tag struct {
	Content  string
	AuthorID snowflake.ID
}

func (m *Module) load(ctx context.Context, guildID snowflake.ID, name string) (*tag, error) {
	var t tag
	var author int64
	err := m.app.DB.QueryRowContext(ctx, `SELECT content, author_id FROM tags WHERE guild_id = ? AND name = ?`, int64(guildID), name).Scan(&t.Content, &author)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, app.Errorf("No tag named `%s`.", name)
	}
	t.AuthorID = snowflake.ID(author)
	return &t, err
}

// canManage: the author or anyone with Manage Messages can edit/delete a tag.
func canManage(e *handler.CommandEvent, t *tag) error {
	if t.AuthorID == e.User().ID || e.Member().Permissions.Has(discord.PermissionManageMessages) {
		return nil
	}
	return app.Errorf("Only the tag's author or moderators can change it.")
}

func (m *Module) get(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	name := normalize(d.String("name"))
	t, err := m.load(e.Ctx, *e.GuildID(), name)
	if err != nil {
		return err
	}
	_, _ = m.app.DB.ExecContext(e.Ctx, `UPDATE tags SET uses = uses + 1 WHERE guild_id = ? AND name = ?`, int64(*e.GuildID()), name)
	msg := discord.MessageCreate{Content: t.Content, AllowedMentions: &discord.AllowedMentions{}}
	if u, ok := d.OptUser("mention"); ok {
		msg.Content = u.Mention() + " " + t.Content
		msg.AllowedMentions.Users = []snowflake.ID{u.ID}
	}
	return e.CreateMessage(msg)
}

func (m *Module) create(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	name := normalize(d.String("name"))
	if !validName.MatchString(name) {
		return app.Errorf("Tag names must be 1-32 characters: lowercase letters, digits, `-` and `_`.")
	}
	res, err := m.app.DB.ExecContext(e.Ctx,
		`INSERT INTO tags (guild_id, name, content, author_id, created_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		int64(*e.GuildID()), name, d.String("content"), int64(e.User().ID), time.Now().Unix())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return app.Errorf("A tag named `%s` already exists.", name)
	}
	return e.CreateMessage(app.Success("Created tag `%s`.", name))
}

func (m *Module) edit(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	name := normalize(d.String("name"))
	t, err := m.load(e.Ctx, *e.GuildID(), name)
	if err != nil {
		return err
	}
	if err := canManage(e, t); err != nil {
		return err
	}
	if _, err := m.app.DB.ExecContext(e.Ctx, `UPDATE tags SET content = ? WHERE guild_id = ? AND name = ?`, d.String("content"), int64(*e.GuildID()), name); err != nil {
		return err
	}
	return e.CreateMessage(app.Success("Updated tag `%s`.", name))
}

func (m *Module) delete(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	name := normalize(d.String("name"))
	t, err := m.load(e.Ctx, *e.GuildID(), name)
	if err != nil {
		return err
	}
	if err := canManage(e, t); err != nil {
		return err
	}
	if _, err := m.app.DB.ExecContext(e.Ctx, `DELETE FROM tags WHERE guild_id = ? AND name = ?`, int64(*e.GuildID()), name); err != nil {
		return err
	}
	return e.CreateMessage(app.Success("Deleted tag `%s`.", name))
}

func (m *Module) list(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	rows, err := m.app.DB.QueryContext(e.Ctx, `SELECT name, uses FROM tags WHERE guild_id = ? ORDER BY name`, int64(*e.GuildID()))
	if err != nil {
		return err
	}
	defer rows.Close()
	var parts []string
	for rows.Next() {
		var name string
		var uses int
		if err := rows.Scan(&name, &uses); err != nil {
			return err
		}
		parts = append(parts, fmt.Sprintf("`%s` (%d)", name, uses))
	}
	if len(parts) == 0 {
		return e.CreateMessage(app.Ephemeral("No tags yet. Create one with `/tag create`."))
	}
	desc := strings.Join(parts, ", ")
	if len(desc) > 4000 {
		desc = desc[:4000] + "…"
	}
	return e.CreateMessage(discord.MessageCreate{
		Embeds: []discord.Embed{{Title: fmt.Sprintf("Tags (%d)", len(parts)), Description: desc, Color: app.ColorInfo}},
		Flags:  discord.MessageFlagEphemeral,
	})
}

func (m *Module) autocomplete(e *handler.AutocompleteEvent) error {
	query := normalize(e.Data.String("name"))
	rows, err := m.app.DB.QueryContext(e.Ctx,
		`SELECT name FROM tags WHERE guild_id = ? AND name LIKE ? ESCAPE '\' ORDER BY uses DESC, name LIMIT 25`,
		int64(*e.GuildID()), "%"+strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(query)+"%")
	if err != nil {
		return err
	}
	defer rows.Close()
	var choices []discord.AutocompleteChoice
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		choices = append(choices, discord.AutocompleteChoiceString{Name: name, Value: name})
	}
	return e.AutocompleteResult(choices)
}
