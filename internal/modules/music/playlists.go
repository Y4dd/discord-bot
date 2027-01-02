package music

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
)

const playlistPageSize = 15

func playlistOpt(desc string) discord.ApplicationCommandOption {
	return discord.ApplicationCommandOptionString{Name: "playlist", Description: desc, Required: true, Autocomplete: true, MaxLength: app.Ptr(100)}
}

func (m *Module) playlistCommand() discord.SlashCommandCreate {
	scopeOpt := discord.ApplicationCommandOptionString{Name: "scope", Description: "Personal (yours, any server) or for this server (DJs/admins edit)",
		Choices: []discord.ApplicationCommandOptionChoiceString{{Name: "Personal", Value: ScopeUser}, {Name: "Server", Value: ScopeGuild}}}
	return discord.SlashCommandCreate{
		Name: "playlist", Description: "Save songs in playlists, for yourself or the whole server", Contexts: app.GuildOnly,
		Options: []discord.ApplicationCommandOption{
			discord.ApplicationCommandOptionSubCommand{Name: "create", Description: "Create an empty playlist",
				Options: []discord.ApplicationCommandOption{
					discord.ApplicationCommandOptionString{Name: "name", Description: "Playlist name", Required: true, MaxLength: app.Ptr(maxPlaylistNameLen)},
					scopeOpt,
				}},
			discord.ApplicationCommandOptionSubCommand{Name: "list", Description: "Your playlists and this server's"},
			discord.ApplicationCommandOptionSubCommand{Name: "show", Description: "Show a playlist's tracks",
				Options: []discord.ApplicationCommandOption{playlistOpt("Playlist"),
					discord.ApplicationCommandOptionInt{Name: "page", Description: "Page", MinValue: app.Ptr(1)}}},
			discord.ApplicationCommandOptionSubCommand{Name: "play", Description: "Queue a whole playlist",
				Options: []discord.ApplicationCommandOption{playlistOpt("Playlist to play"),
					discord.ApplicationCommandOptionBool{Name: "next", Description: "Put it at the front of the queue"}}},
			discord.ApplicationCommandOptionSubCommand{Name: "add", Description: "Add a song, search result, or a whole playlist/album URL",
				Options: []discord.ApplicationCommandOption{playlistOpt("Playlist to add to"),
					discord.ApplicationCommandOptionString{Name: "query", Description: "URL or search terms (playlist/album URLs import every track)", Required: true, MaxLength: app.Ptr(500)},
					fullPlaylistOpt}},
			discord.ApplicationCommandOptionSubCommand{Name: "add-current", Description: "Add the song that's playing now",
				Options: []discord.ApplicationCommandOption{playlistOpt("Playlist to add to")}},
			discord.ApplicationCommandOptionSubCommand{Name: "save-queue", Description: "Save the current queue (incl. now playing) to a playlist",
				Options: []discord.ApplicationCommandOption{
					discord.ApplicationCommandOptionString{Name: "playlist", Description: "Existing playlist, or a new name", Required: true, Autocomplete: true, MaxLength: app.Ptr(100)},
					scopeOpt,
				}},
			discord.ApplicationCommandOptionSubCommand{Name: "remove", Description: "Remove a track from a playlist",
				Options: []discord.ApplicationCommandOption{playlistOpt("Playlist"),
					discord.ApplicationCommandOptionInt{Name: "position", Description: "Track number (see /playlist show)", Required: true, MinValue: app.Ptr(1)}}},
			discord.ApplicationCommandOptionSubCommand{Name: "rename", Description: "Rename a playlist",
				Options: []discord.ApplicationCommandOption{playlistOpt("Playlist"),
					discord.ApplicationCommandOptionString{Name: "name", Description: "New name", Required: true, MaxLength: app.Ptr(maxPlaylistNameLen)}}},
			discord.ApplicationCommandOptionSubCommand{Name: "delete", Description: "Delete a playlist",
				Options: []discord.ApplicationCommandOption{playlistOpt("Playlist to delete")}},
		},
	}
}

func (m *Module) registerPlaylists(r handler.Router) {
	r.Route("/playlist", func(r handler.Router) {
		r.SlashCommand("/create", m.plCreate)
		r.SlashCommand("/list", m.plList)
		r.SlashCommand("/show", m.plShow)
		r.SlashCommand("/play", m.plPlay)
		r.SlashCommand("/add", m.plAdd)
		r.SlashCommand("/add-current", m.plAddCurrent)
		r.SlashCommand("/save-queue", m.plSaveQueue)
		r.SlashCommand("/remove", m.plRemove)
		r.SlashCommand("/rename", m.plRename)
		r.SlashCommand("/delete", m.plDelete)
		for _, sub := range []string{"/show", "/play", "/add", "/add-current", "/save-queue", "/remove", "/rename", "/delete"} {
			r.Autocomplete(sub, m.plAutocomplete)
		}
	})
	r.ButtonComponent("/playlist-delete/{id}", m.plDeleteConfirm)
	r.ButtonComponent("/playlist-page/{id}/{page}", m.plPage)
	r.ButtonComponent("/music-like", m.like)
}

// ---- access ----

// findPlaylist resolves the "playlist" option: an ID picked from autocomplete, or a typed name.
// It only returns playlists the user may see (their own, or this server's).
func (m *Module) findPlaylist(ctx context.Context, guildID, userID snowflake.ID, ref string) (*Playlist, error) {
	ref = strings.TrimSpace(ref)
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
		p, err := m.playlists.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if p != nil && visible(p, guildID, userID) {
			return p, nil
		}
	}
	p, err := m.playlists.ByName(ctx, userID, guildID, ref)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, app.Errorf("No playlist called **%s**. See `/playlist list`.", ref)
	}
	return p, nil
}

func visible(p *Playlist, guildID, userID snowflake.ID) bool {
	return (p.Scope == ScopeUser && p.OwnerID == userID) || (p.Scope == ScopeGuild && p.OwnerID == guildID)
}

// canEditServerPlaylists: DJs and admins curate server playlists, even when music is open to everyone.
func (m *Module) canEditServerPlaylists(ctx context.Context, guildID snowflake.ID, member *discord.ResolvedMember) error {
	if member.Permissions.Has(discord.PermissionManageGuild) {
		return nil
	}
	cfg, err := m.app.Settings.Get(ctx, guildID)
	if err != nil {
		return err
	}
	if cfg.DJRole != 0 && slices.Contains(member.RoleIDs, cfg.DJRole) {
		return nil
	}
	if cfg.DJRole == 0 {
		return app.Errorf("Only admins can change server playlists (no DJ role is set up).")
	}
	return app.Errorf("Only the %s role and admins can change server playlists.", discord.RoleMention(cfg.DJRole))
}

func (m *Module) canEdit(ctx context.Context, p *Playlist, guildID snowflake.ID, member *discord.ResolvedMember) error {
	if p.Scope == ScopeUser {
		if p.OwnerID != member.User.ID {
			return app.Errorf("That's someone else's playlist.")
		}
		return nil
	}
	return m.canEditServerPlaylists(ctx, guildID, member)
}

// editable resolves the playlist option and checks edit rights.
func (m *Module) editable(e *handler.CommandEvent, d discord.SlashCommandInteractionData) (*Playlist, error) {
	p, err := m.findPlaylist(e.Ctx, *e.GuildID(), e.User().ID, d.String("playlist"))
	if err != nil {
		return nil, err
	}
	return p, m.canEdit(e.Ctx, p, *e.GuildID(), e.Member())
}

// ---- commands ----

func (m *Module) plCreate(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	p, err := m.CreatePlaylist(e.Ctx, *e.GuildID(), e.Member(), d.String("scope"), d.String("name"))
	if err != nil {
		return err
	}
	return e.CreateMessage(app.Success("Created **%s**. Add songs with `/playlist add`.", p.Label()))
}

func (m *Module) plList(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	list, err := m.playlists.Visible(e.Ctx, e.User().ID, *e.GuildID())
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return e.CreateMessage(app.Ephemeral("No playlists yet. Create one with `/playlist create`, or press ❤️ on the now-playing message."))
	}
	var mine, server strings.Builder
	for _, p := range list {
		line := fmt.Sprintf("**%s** · %d track%s\n", p.Name, p.Tracks, app.Plural(p.Tracks))
		if p.Scope == ScopeUser {
			mine.WriteString(line)
		} else {
			server.WriteString(line)
		}
	}
	or := func(b *strings.Builder) string {
		if b.Len() == 0 {
			return "*none*"
		}
		return b.String()
	}
	return e.CreateMessage(discord.MessageCreate{
		// Two embeds rather than two fields: a field holds 1024 characters, about 15 long names.
		Embeds: []discord.Embed{
			{Title: "👤 Your playlists", Description: or(&mine), Color: app.ColorInfo},
			{Title: "🏠 This server's playlists", Description: or(&server), Color: app.ColorInfo},
		},
		Flags: discord.MessageFlagEphemeral,
	})
}

func (m *Module) plShow(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	p, err := m.findPlaylist(e.Ctx, *e.GuildID(), e.User().ID, d.String("playlist"))
	if err != nil {
		return err
	}
	embed, buttons, err := m.playlistMessage(e.Ctx, p, d.Int("page"))
	if err != nil {
		return err
	}
	return e.CreateMessage(discord.MessageCreate{Embeds: []discord.Embed{embed}, Components: buttons, Flags: discord.MessageFlagEphemeral})
}

func (m *Module) plPage(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	id, _ := strconv.ParseInt(e.Vars["id"], 10, 64)
	p, err := m.Playlist(e.Ctx, *e.GuildID(), e.Member(), id)
	if err != nil {
		return err
	}
	page, _ := strconv.Atoi(e.Vars["page"])
	embed, buttons, err := m.playlistMessage(e.Ctx, p, page)
	if err != nil {
		return err
	}
	return e.UpdateMessage(discord.MessageUpdate{Embeds: &[]discord.Embed{embed}, Components: &buttons})
}

func (m *Module) playlistMessage(ctx context.Context, p *Playlist, page int) (discord.Embed, []discord.LayoutComponent, error) {
	tracks, err := m.playlists.Tracks(ctx, p.ID)
	if err != nil {
		return discord.Embed{}, nil, err
	}
	pages := max(1, (len(tracks)+playlistPageSize-1)/playlistPageSize)
	page = min(max(page, 1), pages)
	var b strings.Builder
	var total time.Duration
	for _, t := range tracks {
		total += t.Duration
	}
	if len(tracks) == 0 {
		b.WriteString("*Empty. Add songs with `/playlist add`.*")
	}
	start := (page - 1) * playlistPageSize
	for i := start; i < min(start+playlistPageSize, len(tracks)); i++ {
		fmt.Fprintf(&b, "`%d.` %s `%s`\n", i+1, trackLink(&tracks[i]), formatLength(&tracks[i]))
	}
	return discord.Embed{Title: p.Label(), Description: b.String(), Color: app.ColorInfo,
		Footer: &discord.EmbedFooter{Text: fmt.Sprintf("Page %d/%d · %d track%s · %s", page, pages, len(tracks), app.Plural(len(tracks)), formatClock(total))},
	}, app.Pager(fmt.Sprintf("/playlist-page/%d", p.ID), page, pages), nil
}

func (m *Module) plPlay(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	guildID := *e.GuildID()
	channelID, err := m.StartableChannel(e.Ctx, guildID, e.Member())
	if err != nil {
		return err
	}
	p, err := m.findPlaylist(e.Ctx, guildID, e.User().ID, d.String("playlist"))
	if err != nil {
		return err
	}
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	res, err := m.PlayPlaylist(e.Ctx, PlayRequest{
		GuildID: guildID, VoiceChannel: channelID, TextChannel: e.Channel().ID(), Member: e.Member(), Next: d.Bool("next"),
	}, p)
	if err != nil {
		return err
	}
	msg := fmt.Sprintf("📃 Queued **%d tracks** from **%s**.", len(res.Tracks), p.Label())
	_, err = e.UpdateInteractionResponse(discord.MessageUpdate{Content: &msg})
	return err
}

func (m *Module) plAdd(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	p, err := m.editable(e, d)
	if err != nil {
		return err
	}
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	resolved, isList, err := m.resolver.Resolve(e.Ctx, d.String("query"), d.Bool(fullPlaylistOpt.Name), e.User().ID)
	if err != nil {
		return app.Errorf("Couldn't load that: %s", err.Error())
	}
	n, err := m.playlists.Append(e.Ctx, p.ID, resolved, e.User().ID)
	if err != nil {
		return err
	}
	var msg string
	switch {
	case isList && n < len(resolved):
		msg = fmt.Sprintf("➕ Imported **%d** of %d tracks into **%s** (the playlist is now full at %d).", n, len(resolved), p.Label(), maxPlaylistLen)
	case isList:
		msg = fmt.Sprintf("➕ Imported **%d tracks** into **%s**.", n, p.Label())
	default:
		msg = fmt.Sprintf("➕ Added %s to **%s**.", trackLink(&resolved[0]), p.Label())
	}
	_, err = e.UpdateInteractionResponse(discord.MessageUpdate{Content: &msg, AllowedMentions: &discord.AllowedMentions{}})
	return err
}

func (m *Module) plAddCurrent(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	player := m.player(*e.GuildID())
	if player == nil || player.Snapshot().Current == nil {
		return app.Errorf("Nothing is playing.")
	}
	cur := *player.Snapshot().Current
	p, err := m.editable(e, d)
	if err != nil {
		return err
	}
	if _, err := m.playlists.Append(e.Ctx, p.ID, []Track{cur}, e.User().ID); err != nil {
		return err
	}
	return e.CreateMessage(app.Success("Added %s to **%s**.", trackLink(&cur), p.Label()))
}

func (m *Module) plSaveQueue(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	guildID, user := *e.GuildID(), e.User()
	player := m.player(guildID)
	if player == nil {
		return app.Errorf("Nothing is playing.")
	}
	snap := player.Snapshot()
	var tracks []Track
	if snap.Current != nil {
		tracks = append(tracks, *snap.Current)
	}
	for _, t := range snap.Queue {
		tracks = append(tracks, *t)
	}
	if len(tracks) == 0 {
		return app.Errorf("The queue is empty.")
	}

	ref := d.String("playlist")
	p, err := m.findPlaylist(e.Ctx, guildID, user.ID, ref)
	created := false
	var notFound *app.UserError
	if err != nil && !errors.As(err, &notFound) {
		return err
	}
	if err != nil {
		// Not an existing playlist: create it under the chosen scope.
		if p, err = m.CreatePlaylist(e.Ctx, guildID, e.Member(), d.String("scope"), ref); err != nil {
			return err
		}
		created = true
	} else if err := m.canEdit(e.Ctx, p, guildID, e.Member()); err != nil {
		return err
	}
	n, err := m.playlists.Append(e.Ctx, p.ID, tracks, user.ID)
	if err != nil {
		return err
	}
	verb := "Added"
	if created {
		verb = "Saved"
	}
	msg := fmt.Sprintf("%s **%d track%s** to **%s**.", verb, n, app.Plural(n), p.Label())
	if n < len(tracks) {
		msg += fmt.Sprintf(" %d didn't fit (limit %d).", len(tracks)-n, maxPlaylistLen)
	}
	return e.CreateMessage(app.Success("%s", msg))
}

func (m *Module) plRemove(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	p, err := m.editable(e, d)
	if err != nil {
		return err
	}
	title, err := m.playlists.RemoveAt(e.Ctx, p.ID, d.Int("position"))
	if err != nil {
		return err
	}
	return e.CreateMessage(app.Success("Removed **%s** from **%s**.", title, p.Label()))
}

func (m *Module) plRename(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	p, err := m.editable(e, d)
	if err != nil {
		return err
	}
	old := p.Label()
	if err := m.playlists.Rename(e.Ctx, p, d.String("name")); err != nil {
		return err
	}
	return e.CreateMessage(app.Success("Renamed **%s** to **%s**.", old, p.Label()))
}

func (m *Module) plDelete(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	p, err := m.editable(e, d)
	if err != nil {
		return err
	}
	return e.CreateMessage(discord.MessageCreate{
		Content: fmt.Sprintf("Delete **%s** and its %d track%s? This can't be undone.", p.Label(), p.Tracks, app.Plural(p.Tracks)),
		Components: []discord.LayoutComponent{discord.NewActionRow(
			discord.NewDangerButton("Delete playlist", fmt.Sprintf("/playlist-delete/%d", p.ID)),
		)},
		Flags: discord.MessageFlagEphemeral,
	})
}

func (m *Module) plDeleteConfirm(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	id, _ := strconv.ParseInt(e.Vars["id"], 10, 64)
	p, err := m.playlists.Get(e.Ctx, id)
	if err != nil {
		return err
	}
	if p == nil || !visible(p, *e.GuildID(), e.User().ID) {
		return app.Errorf("That playlist no longer exists.")
	}
	if err := m.canEdit(e.Ctx, p, *e.GuildID(), e.Member()); err != nil {
		return err
	}
	if err := m.playlists.Delete(e.Ctx, p.ID); err != nil {
		return err
	}
	return e.UpdateMessage(discord.MessageUpdate{
		Content:    app.Ptr(fmt.Sprintf("🗑 Deleted **%s**.", p.Label())),
		Components: &[]discord.LayoutComponent{},
	})
}

// like adds the current track to the presser's personal "Liked songs".
func (m *Module) like(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	player := m.player(*e.GuildID())
	if player == nil || player.Snapshot().Current == nil {
		return app.Errorf("Nothing is playing.")
	}
	cur := *player.Snapshot().Current
	p, err := m.playlists.Liked(e.Ctx, e.User().ID)
	if err != nil {
		return err
	}
	if dup, err := m.playlists.Contains(e.Ctx, p.ID, cur.Playable); err != nil {
		return err
	} else if dup {
		return e.CreateMessage(app.Ephemeral("%s is already in your **%s**.", trackLink(&cur), likedPlaylistName))
	}
	if _, err := m.playlists.Append(e.Ctx, p.ID, []Track{cur}, e.User().ID); err != nil {
		return err
	}
	return e.CreateMessage(app.Ephemeral("❤️ Added %s to your **%s**. Play it with `/playlist play`.", trackLink(&cur), likedPlaylistName))
}

func (m *Module) plAutocomplete(e *handler.AutocompleteEvent) error {
	if e.Data.Focused().Name != "playlist" {
		return e.AutocompleteResult(nil)
	}
	list, err := m.playlists.Visible(e.Ctx, e.User().ID, *e.GuildID())
	if err != nil {
		return err
	}
	query := strings.ToLower(strings.TrimSpace(e.Data.String("playlist")))
	var choices []discord.AutocompleteChoice
	for _, p := range list {
		if len(choices) == 25 {
			break
		}
		if query != "" && !strings.Contains(strings.ToLower(p.Name), query) {
			continue
		}
		name := fmt.Sprintf("%s · %d track%s", p.Label(), p.Tracks, app.Plural(p.Tracks))
		choices = append(choices, discord.AutocompleteChoiceString{Name: name, Value: strconv.FormatInt(p.ID, 10)})
	}
	return e.AutocompleteResult(choices)
}
