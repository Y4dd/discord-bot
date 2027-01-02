package web

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/modules/music"
)

type trackJSON struct {
	ID        uint64       `json:"id"`
	Title     string       `json:"title"`
	URL       string       `json:"url"`
	Duration  float64      `json:"duration"` // seconds; 0 = unknown or live
	Source    music.Source `json:"source"`
	Requester snowflake.ID `json:"requester"`
}

func toTrack(t *music.Track) trackJSON {
	return trackJSON{t.ID, t.Title, t.URL, t.Duration.Seconds(), t.Source, t.Requester}
}

type musicStateJSON struct {
	Active     bool        `json:"active"`
	Channel    string      `json:"channel,omitempty"`
	Current    *trackJSON  `json:"current"`
	Position   float64     `json:"position"`
	Paused     bool        `json:"paused"`
	Loading    bool        `json:"loading"`
	Loop       string      `json:"loop"`
	Volume     int         `json:"volume"`
	LastAction string      `json:"last_action"`
	QueueRev   string      `json:"queue_rev"`
	QueueLen   int         `json:"queue_length"`
	Queue      []trackJSON `json:"queue,omitempty"` // omitted when the client already has queue_rev
	// People maps the requesters in this response.
	People map[snowflake.ID]person `json:"people,omitempty"`
	// Blocked says why the user can't control (or, when nothing plays, start) music. Empty = they can.
	Blocked string `json:"blocked"`
}

func (s *Server) musicState(r *request) (any, error) {
	out := musicStateJSON{Loop: music.LoopOff.String(), Volume: 100}
	p := s.music.Player(r.guildID)
	var err error
	if p == nil {
		_, err = s.music.StartableChannel(r.Context(), r.guildID, r.member)
	} else {
		_, err = s.music.Authorize(r.Context(), r.guildID, r.member)
	}
	var denied *app.UserError
	if errors.As(err, &denied) {
		out.Blocked = s.plain(r, denied.Msg)
	} else if err != nil {
		return nil, err
	}
	if p == nil {
		return out, nil
	}

	snap := p.Snapshot()
	out.Active, out.Channel = true, strings.TrimPrefix(s.channelFor(r, p.Channel()), "#")
	out.Position, out.Paused, out.Loading = snap.Position.Seconds(), snap.Paused, snap.Loading
	out.Loop, out.Volume, out.LastAction, out.QueueLen = snap.Loop.String(), snap.Volume, snap.LastAction, len(snap.Queue)
	var ids []snowflake.ID
	if snap.Current != nil {
		t := toTrack(snap.Current)
		out.Current = &t
		ids = append(ids, t.Requester)
	}
	out.QueueRev = queueRev(snap.Queue)
	if r.URL.Query().Get("rev") != out.QueueRev {
		out.Queue = make([]trackJSON, len(snap.Queue))
		for i, t := range snap.Queue {
			out.Queue[i] = toTrack(t)
			ids = append(ids, t.Requester)
		}
	}
	out.People = s.people(r.Context(), r.guildID, ids...)
	return out, nil
}

// queueRev fingerprints the queue's contents and order, so polling clients only download changes.
func queueRev(queue []*music.Track) string {
	h := fnv.New64a()
	for _, t := range queue {
		_ = binary.Write(h, binary.LittleEndian, t.ID)
	}
	return strconv.FormatUint(h.Sum64(), 36)
}

type musicActionJSON struct {
	Query        string  `json:"query"`
	FullPlaylist bool    `json:"full_playlist"`
	Next         bool    `json:"next"`
	ID           uint64  `json:"id"`
	To           int     `json:"to"`
	Volume       int     `json:"volume"`
	Position     float64 `json:"position"`
	Mode         string  `json:"mode"`
}

func (s *Server) musicAction(r *request) (any, error) {
	var in musicActionJSON
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	action := r.PathValue("action")
	if action == "play" {
		return s.play(r, in)
	}
	if action == "like" {
		return s.like(r)
	}

	p, err := s.music.Authorize(r.Context(), r.guildID, r.member)
	if err != nil {
		return nil, err
	}
	name := r.member.User.EffectiveName()
	// note reports the action on Discord's now-playing message without making the browser wait for it.
	note := func(format string, args ...any) { p.Note(fmt.Sprintf(format, args...) + " by " + name) }

	switch action {
	case "pause":
		if !p.SetPaused(true) {
			return nil, app.Errorf("Already paused (or nothing is playing).")
		}
		note("⏸ Paused")
	case "resume":
		if !p.SetPaused(false) {
			return nil, app.Errorf("Not paused.")
		}
		note("▶️ Resumed")
	case "skip":
		t := p.Skip()
		if t == nil {
			return nil, app.Errorf("Nothing to skip.")
		}
		note("⏭ Skipped %s", t.Title)
	case "stop":
		s.music.Stop(r.guildID, name)
	case "seek":
		if math.IsNaN(in.Position) || in.Position < 0 || in.Position > 7*24*3600 {
			return nil, app.Errorf("Invalid position.")
		}
		pos := time.Duration(in.Position * float64(time.Second))
		if err := p.Seek(pos); err != nil {
			return nil, err
		}
		note("⏩ Seeked to %s", pos.Round(time.Second))
	case "volume":
		if in.Volume < 0 || in.Volume > 200 {
			return nil, app.Errorf("Volume must be between 0 and 200.")
		}
		p.SetVolume(in.Volume)
		note("🔊 Volume %d%%", in.Volume)
	case "loop":
		mode, ok := map[string]music.LoopMode{"off": music.LoopOff, "track": music.LoopTrack, "queue": music.LoopQueue}[in.Mode]
		if !ok {
			return nil, app.Errorf("Unknown loop mode.")
		}
		p.SetLoop(mode)
		note("🔁 Loop %s", mode)
	case "shuffle":
		p.Shuffle()
		note("🔀 Shuffled")
	case "move":
		t, pos, err := p.MoveID(in.ID, in.To)
		if err != nil {
			return nil, err
		}
		note("↕️ Moved %s to #%d", t.Title, pos)
	case "jump":
		t, err := p.JumpID(in.ID)
		if err != nil {
			return nil, err
		}
		note("⏭ Jumped to %s", t.Title)
	case "remove":
		t, err := p.RemoveID(in.ID)
		if err != nil {
			return nil, err
		}
		note("🗑 Removed %s", t.Title)
		return message{"Removed " + t.Title}, nil
	case "clear":
		n := p.Clear()
		note("🧹 Cleared %d tracks", n)
		return message{fmt.Sprintf("Cleared %d tracks", n)}, nil
	case "dedupe":
		n := p.Dedupe()
		if n == 0 {
			return message{"No duplicates in the queue"}, nil
		}
		note("🧹 Removed %d duplicates", n)
		return message{fmt.Sprintf("Removed %d duplicates", n)}, nil
	default:
		return nil, app.Errorf("Unknown action.")
	}
	return nil, nil
}

func (s *Server) playRequest(r *request, next bool) (music.PlayRequest, error) {
	channel, err := s.music.StartableChannel(r.Context(), r.guildID, r.member)
	return music.PlayRequest{GuildID: r.guildID, VoiceChannel: channel, Member: r.member, Next: next}, err
}

func (s *Server) play(r *request, in musicActionJSON) (any, error) {
	if in.Query == "" || len(in.Query) > 500 {
		return nil, app.Errorf("Enter a link or something to search for.")
	}
	req, err := s.playRequest(r, in.Next)
	if err != nil {
		return nil, err
	}
	res, err := s.music.PlayQuery(r.Context(), req, in.Query, in.FullPlaylist)
	if err != nil {
		return nil, err
	}
	switch {
	case res.IsPlaylist:
		return message{fmt.Sprintf("Queued %d tracks", len(res.Tracks))}, nil
	case res.Position == 0:
		return message{"Starting " + res.Tracks[0].Title}, nil
	default:
		return message{fmt.Sprintf("Queued %s at #%d", res.Tracks[0].Title, res.Position)}, nil
	}
}

func (s *Server) like(r *request) (any, error) {
	tracks, err := s.music.SessionTracks(r.guildID, false)
	if err != nil {
		return nil, err
	}
	store, userID := s.music.Playlists(), r.member.User.ID
	pl, err := store.Liked(r.Context(), userID)
	if err != nil {
		return nil, err
	}
	if dup, err := store.Contains(r.Context(), pl.ID, tracks[0].Playable); err != nil {
		return nil, err
	} else if dup {
		return message{"Already in " + pl.Name}, nil
	}
	if _, err := store.Append(r.Context(), pl.ID, tracks[:1], userID); err != nil {
		return nil, err
	}
	return message{"Added to " + pl.Name}, nil
}
