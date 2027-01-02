package music

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
)

// This file holds the operations shared by the slash commands and the web dashboard.

// Player returns the guild's music session, or nil when nothing is playing.
func (m *Module) Player(guildID snowflake.ID) *Player { return m.player(guildID) }

// Authorize returns the guild's session if member may control it.
func (m *Module) Authorize(ctx context.Context, guildID snowflake.ID, member *discord.ResolvedMember) (*Player, error) {
	return m.authorize(ctx, guildID, member)
}

// Stop ends the guild's session, announcing who did it.
func (m *Module) Stop(guildID snowflake.ID, by string) {
	if p := m.player(guildID); p != nil {
		p.say("⏹ %s stopped the music.", by)
		m.destroy(guildID)
	}
}

// StartableChannel returns the voice channel member would start music in, or why they can't.
func (m *Module) StartableChannel(ctx context.Context, guildID snowflake.ID, member *discord.ResolvedMember) (snowflake.ID, error) {
	if err := m.checkDJ(ctx, guildID, member); err != nil {
		return 0, err
	}
	channelID, ok := m.userChannel(guildID, member.User.ID)
	if !ok {
		return 0, app.Errorf("Join a voice channel first.")
	}
	return channelID, nil
}

type PlayRequest struct {
	GuildID      snowflake.ID
	VoiceChannel snowflake.ID // from StartableChannel
	TextChannel  snowflake.ID // for now-playing messages; 0 keeps the current one, or uses the voice channel's chat
	Member       *discord.ResolvedMember
	Next         bool // add to the front of the queue
}

type PlayResult struct {
	Tracks     []*Track
	IsPlaylist bool
	Position   int // queue position of the first track; 0 = playing right away
	Left       int // tracks that didn't fit in the queue
}

// Count says how many tracks were queued, and how many weren't.
func (r *PlayResult) Count() string {
	n := len(r.Tracks)
	s := fmt.Sprintf("%d track%s", n, app.Plural(n))
	if r.Left > 0 {
		s += fmt.Sprintf(" (%d didn't fit, the queue holds %d)", r.Left, maxQueue)
	}
	return s
}

// PlayQuery resolves a link or search and queues the result.
func (m *Module) PlayQuery(ctx context.Context, r PlayRequest, query string, fullPlaylist bool) (*PlayResult, error) {
	resolved, isPlaylist, err := m.resolver.Resolve(ctx, query, fullPlaylist, r.Member.User.ID)
	if err != nil {
		return nil, app.Errorf("%s", capitalize(err.Error()))
	}
	res, err := m.enqueue(ctx, r, resolved)
	if err != nil {
		return nil, err
	}
	res.IsPlaylist = isPlaylist
	name := r.Member.User.EffectiveName()
	switch p := m.player(r.GuildID); {
	case p == nil:
	case isPlaylist:
		p.Note(fmt.Sprintf("📃 %s queued %s", name, res.Count()))
	case res.Position > 0:
		p.Note("➕ " + name + " queued " + res.Tracks[0].Title)
	}
	return res, nil
}

// PlayPlaylist queues every track of a saved playlist.
func (m *Module) PlayPlaylist(ctx context.Context, r PlayRequest, pl *Playlist) (*PlayResult, error) {
	saved, err := m.playlists.Tracks(ctx, pl.ID)
	if err != nil {
		return nil, err
	}
	if len(saved) == 0 {
		return nil, app.Errorf("**%s** is empty.", pl.Label())
	}
	for i := range saved {
		saved[i].Requester = r.Member.User.ID
	}
	res, err := m.enqueue(ctx, r, saved)
	if err != nil {
		return nil, err
	}
	res.IsPlaylist = true
	if p := m.player(r.GuildID); p != nil {
		p.Note(fmt.Sprintf("📃 %s queued %s", r.Member.User.EffectiveName(), pl.Name))
	}
	return res, nil
}

func (m *Module) enqueue(ctx context.Context, r PlayRequest, tracks []Track) (*PlayResult, error) {
	// Playlists may hold links from before they were limited to known sites.
	tracks = slices.DeleteFunc(tracks, func(t Track) bool { return Classify(t.Playable).Source == SourceRefused })
	if len(tracks) == 0 {
		return nil, app.Errorf("Those links are from a site I no longer play.")
	}
	p, err := m.join(ctx, r.GuildID, r.VoiceChannel, r.TextChannel)
	if err != nil {
		return nil, err
	}
	res := &PlayResult{Tracks: make([]*Track, len(tracks))}
	for i := range tracks {
		res.Tracks[i] = &tracks[i]
	}
	n, pos, err := p.Enqueue(res.Tracks, r.Next)
	if err != nil {
		return nil, err
	}
	res.Left, res.Tracks, res.Position = len(tracks)-n, res.Tracks[:n], pos
	return res, nil
}

// ---- playlists ----

func (m *Module) Playlists() *PlaylistStore { return m.playlists }

// Playlist returns a playlist member may see: their own, or one of this server's.
func (m *Module) Playlist(ctx context.Context, guildID snowflake.ID, member *discord.ResolvedMember, id int64) (*Playlist, error) {
	p, err := m.playlists.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if p == nil || !visible(p, guildID, member.User.ID) {
		return nil, app.Errorf("That playlist no longer exists.")
	}
	return p, nil
}

// EditablePlaylist is Playlist, but fails if member may not change it.
func (m *Module) EditablePlaylist(ctx context.Context, guildID snowflake.ID, member *discord.ResolvedMember, id int64) (*Playlist, error) {
	p, err := m.Playlist(ctx, guildID, member, id)
	if err != nil {
		return nil, err
	}
	return p, m.canEdit(ctx, p, guildID, member)
}

// CreatePlaylist creates a personal or server playlist, checking that member may do so.
func (m *Module) CreatePlaylist(ctx context.Context, guildID snowflake.ID, member *discord.ResolvedMember, scope, name string) (*Playlist, error) {
	owner := member.User.ID
	if scope == ScopeGuild {
		if err := m.canEditServerPlaylists(ctx, guildID, member); err != nil {
			return nil, err
		}
		owner = guildID
	} else {
		scope = ScopeUser
	}
	return m.playlists.Create(ctx, scope, owner, name, member.User.ID)
}

// CanEditServerPlaylists reports whether member may change this server's playlists.
func (m *Module) CanEditServerPlaylists(ctx context.Context, guildID snowflake.ID, member *discord.ResolvedMember) (bool, error) {
	err := m.canEditServerPlaylists(ctx, guildID, member)
	var denied *app.UserError
	if errors.As(err, &denied) {
		return false, nil
	}
	return err == nil, err
}

// AddToPlaylist resolves a link or search and appends the result. Returns how many tracks were added, and how many were found.
func (m *Module) AddToPlaylist(ctx context.Context, pl *Playlist, userID snowflake.ID, query string, fullPlaylist bool) (added, found int, err error) {
	resolved, _, err := m.resolver.Resolve(ctx, query, fullPlaylist, userID)
	if err != nil {
		return 0, 0, app.Errorf("%s", capitalize(err.Error()))
	}
	added, err = m.playlists.Append(ctx, pl.ID, resolved, userID)
	return added, len(resolved), err
}

// SessionTracks returns copies of the current track and, if withQueue, the queue behind it.
func (m *Module) SessionTracks(guildID snowflake.ID, withQueue bool) ([]Track, error) {
	p := m.player(guildID)
	if p == nil {
		return nil, app.Errorf("Nothing is playing.")
	}
	s := p.Snapshot()
	var tracks []Track
	if s.Current != nil {
		tracks = append(tracks, *s.Current)
	}
	if withQueue {
		for _, t := range s.Queue {
			tracks = append(tracks, *t)
		}
	}
	if len(tracks) == 0 {
		return nil, app.Errorf("Nothing is playing.")
	}
	return tracks, nil
}
