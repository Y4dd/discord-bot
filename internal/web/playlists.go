package web

import (
	"fmt"

	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/modules/music"
)

type playlistJSON struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Scope    string `json:"scope"`
	Tracks   int    `json:"tracks"`
	Editable bool   `json:"editable"`
}

func toPlaylist(p *music.Playlist, canEditServer bool) playlistJSON {
	return playlistJSON{p.ID, p.Name, p.Scope, p.Tracks, p.Scope == music.ScopeUser || canEditServer}
}

func (s *Server) listPlaylists(r *request) (any, error) {
	list, err := s.music.Playlists().Visible(r.Context(), r.member.User.ID, r.guildID)
	if err != nil {
		return nil, err
	}
	canEdit, err := s.music.CanEditServerPlaylists(r.Context(), r.guildID, r.member)
	if err != nil {
		return nil, err
	}
	out := make([]playlistJSON, len(list))
	for i := range list {
		out[i] = toPlaylist(&list[i], canEdit)
	}
	return map[string]any{"playlists": out, "can_edit_server": canEdit}, nil
}

func (s *Server) createPlaylist(r *request) (any, error) {
	var in struct {
		Name  string `json:"name"`
		Scope string `json:"scope"`
	}
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	p, err := s.music.CreatePlaylist(r.Context(), r.guildID, r.member, in.Scope, in.Name)
	if err != nil {
		return nil, err
	}
	return toPlaylist(p, true), nil
}

// playlist loads the {id} playlist, requiring edit rights if edit is set.
func (s *Server) playlist(r *request, edit bool) (*music.Playlist, error) {
	id, err := r.pathInt("id")
	if err != nil {
		return nil, err
	}
	if edit {
		return s.music.EditablePlaylist(r.Context(), r.guildID, r.member, id)
	}
	return s.music.Playlist(r.Context(), r.guildID, r.member, id)
}

func (s *Server) showPlaylist(r *request) (any, error) {
	p, err := s.playlist(r, false)
	if err != nil {
		return nil, err
	}
	canEdit, err := s.music.CanEditServerPlaylists(r.Context(), r.guildID, r.member)
	if err != nil {
		return nil, err
	}
	tracks, err := s.music.Playlists().Tracks(r.Context(), p.ID)
	if err != nil {
		return nil, err
	}
	out := make([]trackJSON, len(tracks))
	ids := make([]snowflake.ID, len(tracks))
	for i := range tracks {
		out[i], ids[i] = toTrack(&tracks[i]), tracks[i].Requester
	}
	return map[string]any{"playlist": toPlaylist(p, canEdit), "tracks": out, "people": s.people(r.Context(), r.guildID, ids...)}, nil
}

func (s *Server) renamePlaylist(r *request) (any, error) {
	var in struct {
		Name string `json:"name"`
	}
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	p, err := s.playlist(r, true)
	if err != nil {
		return nil, err
	}
	return nil, s.music.Playlists().Rename(r.Context(), p, in.Name)
}

func (s *Server) deletePlaylist(r *request) (any, error) {
	p, err := s.playlist(r, true)
	if err != nil {
		return nil, err
	}
	return nil, s.music.Playlists().Delete(r.Context(), p.ID)
}

func (s *Server) playPlaylist(r *request) (any, error) {
	var in struct {
		Next bool `json:"next"`
	}
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	p, err := s.playlist(r, false)
	if err != nil {
		return nil, err
	}
	req, err := s.playRequest(r, in.Next)
	if err != nil {
		return nil, err
	}
	res, err := s.music.PlayPlaylist(r.Context(), req, p)
	if err != nil {
		return nil, err
	}
	return message{fmt.Sprintf("Queued %s from %s", res.Count(), p.Name)}, nil
}

// addToPlaylist appends a search result or link, the current track, or the whole queue.
func (s *Server) addToPlaylist(r *request) (any, error) {
	var in struct {
		From         string `json:"from"` // query | current | queue
		Query        string `json:"query"`
		FullPlaylist bool   `json:"full_playlist"`
	}
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	p, err := s.playlist(r, true)
	if err != nil {
		return nil, err
	}
	var n, found int
	switch in.From {
	case "current", "queue":
		tracks, err := s.music.SessionTracks(r.guildID, in.From == "queue")
		if err != nil {
			return nil, err
		}
		found = len(tracks)
		n, err = s.music.Playlists().Append(r.Context(), p.ID, tracks, r.member.User.ID)
		if err != nil {
			return nil, err
		}
	case "query":
		if in.Query == "" || len(in.Query) > 500 {
			return nil, app.Errorf("Enter a link or something to search for.")
		}
		if n, found, err = s.music.AddToPlaylist(r.Context(), p, r.member.User.ID, in.Query, in.FullPlaylist); err != nil {
			return nil, err
		}
	default:
		return nil, app.Errorf("Invalid request.")
	}
	if n < found {
		return message{fmt.Sprintf("Added %d of %d tracks: %s is now full", n, found, p.Name)}, nil
	}
	if n == 1 {
		return message{"Added 1 track to " + p.Name}, nil
	}
	return message{fmt.Sprintf("Added %d tracks to %s", n, p.Name)}, nil
}

func (s *Server) movePlaylistTrack(r *request) (any, error) {
	var in struct {
		To int `json:"to"`
	}
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	p, track, err := s.playlistTrack(r)
	if err != nil {
		return nil, err
	}
	return nil, s.music.Playlists().Move(r.Context(), p.ID, track, in.To)
}

func (s *Server) removePlaylistTrack(r *request) (any, error) {
	p, track, err := s.playlistTrack(r)
	if err != nil {
		return nil, err
	}
	pos, err := s.music.Playlists().PositionOf(r.Context(), p.ID, track)
	if err != nil {
		return nil, err
	}
	title, err := s.music.Playlists().RemoveAt(r.Context(), p.ID, pos)
	if err != nil {
		return nil, err
	}
	return message{"Removed " + title}, nil
}

func (s *Server) playlistTrack(r *request) (*music.Playlist, uint64, error) {
	track, err := r.pathInt("track")
	if err != nil {
		return nil, 0, err
	}
	p, err := s.playlist(r, true)
	return p, uint64(track), err
}
