package web

import (
	"context"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/modules/events"
	"github.com/Y4dd/jester/internal/modules/leveling"
	"github.com/Y4dd/jester/internal/modules/moderation"
)

const pageSize = 25

func (s *Server) overview(r *request) (any, error) {
	out := map[string]any{
		"uptime":  int(time.Since(s.started).Seconds()),
		"latency": -1,
	}
	if gw := s.app.Client.Gateway; gw != nil {
		if l := gw.Latency(); l > 0 {
			out["latency"] = l.Milliseconds()
		}
	}
	listening := 0
	for vs := range s.app.Client.Caches.VoiceStates(r.guildID) {
		if vs.ChannelID != nil && vs.UserID != s.app.Client.ApplicationID {
			listening++
		}
	}
	out["in_voice"] = listening

	upcoming, err := s.upcoming(r.Context(), r.guildID)
	if err != nil {
		return nil, err
	}
	out["events"] = upcoming[:min(3, len(upcoming))]
	top, _, err := s.ranking(r.Context(), r.guildID, 5, 0)
	if err != nil {
		return nil, err
	}
	out["top"] = top
	if r.can(discord.PermissionModerateMembers) {
		cases, _, err := s.caseList(r.Context(), r.guildID, moderation.CaseFilter{Limit: 5})
		if err != nil {
			return nil, err
		}
		out["cases"] = cases
	}
	return out, nil
}

// ---- leaderboard ----

type rankJSON struct {
	Rank     int    `json:"rank"`
	User     person `json:"user"`
	Level    int    `json:"level"`
	XP       int64  `json:"xp"`
	Into     int64  `json:"into"` // progress within the level
	Needed   int64  `json:"needed"`
	Messages int    `json:"messages"`
}

func (s *Server) ranking(ctx context.Context, guildID snowflake.ID, limit, offset int) ([]rankJSON, int, error) {
	var total int
	if err := s.app.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM member_xp WHERE guild_id = ? AND xp > 0`, int64(guildID)).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.app.DB.QueryContext(ctx,
		`SELECT user_id, xp, messages FROM member_xp WHERE guild_id = ? AND xp > 0 ORDER BY xp DESC, user_id LIMIT ? OFFSET ?`,
		int64(guildID), limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []rankJSON{}
	var ids []snowflake.ID
	for rows.Next() {
		var uid int64
		e := rankJSON{Rank: offset + len(out) + 1}
		if err := rows.Scan(&uid, &e.XP, &e.Messages); err != nil {
			return nil, 0, err
		}
		e.Level, e.Into, e.Needed = leveling.LevelFromXP(e.XP)
		out, ids = append(out, e), append(ids, snowflake.ID(uid))
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	rows.Close() // the bot has few database connections, and looking up names can take seconds
	people := s.people(ctx, guildID, ids...)
	for i, id := range ids {
		out[i].User = people[id]
	}
	return out, total, nil
}

func (s *Server) leaderboard(r *request) (any, error) {
	cfg, err := s.app.Settings.Get(r.Context(), r.guildID)
	if err != nil {
		return nil, err
	}
	entries, total, err := s.ranking(r.Context(), r.guildID, pageSize, (r.page()-1)*pageSize)
	if err != nil {
		return nil, err
	}
	return map[string]any{"enabled": cfg.LevelingEnabled, "entries": entries, "total": total, "page_size": pageSize}, nil
}

// ---- events and giveaways ----

type eventJSON struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Where       string    `json:"where"`
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
	Repeats     string    `json:"repeats"`
	Going       int       `json:"going"`
	Maybe       int       `json:"maybe"`
	URL         string    `json:"url,omitempty"`
}

func (s *Server) upcoming(ctx context.Context, guildID snowflake.ID) ([]eventJSON, error) {
	list, err := s.events.Active(ctx, guildID)
	if err != nil {
		return nil, err
	}
	out := make([]eventJSON, len(list))
	for i, e := range list {
		rsvps, err := s.events.RSVPs(ctx, e.ID, e.NextStart)
		if err != nil {
			return nil, err
		}
		where := e.Location
		if e.ChannelID != 0 {
			where = s.channelName(e.ChannelID)
		}
		out[i] = eventJSON{ID: e.ID, Name: e.Name, Description: e.Description, Where: where, Start: e.NextStart, End: e.NextEnd(),
			Going: len(rsvps["going"]), Maybe: len(rsvps["maybe"])}
		if e.RRule != "" {
			out[i].Repeats = events.DescribeRecurrence(e.RRule)
		}
		if e.DiscordEventID != 0 {
			out[i].URL = "https://discord.com/events/" + guildID.String() + "/" + e.DiscordEventID.String()
		}
	}
	return out, nil
}

type giveawayJSON struct {
	ID      int64     `json:"id"`
	Prize   string    `json:"prize"`
	Winners int       `json:"winners"`
	Entries int       `json:"entries"`
	EndsAt  time.Time `json:"ends_at"`
	Channel string    `json:"channel"`
	URL     string    `json:"url"`
}

func (s *Server) listEvents(r *request) (any, error) {
	upcoming, err := s.upcoming(r.Context(), r.guildID)
	if err != nil {
		return nil, err
	}
	rows, err := s.app.DB.QueryContext(r.Context(), `SELECT g.id, g.prize, g.winners, g.ends_at, g.channel_id, g.message_id,
			(SELECT COUNT(*) FROM giveaway_entries e WHERE e.giveaway_id = g.id)
		FROM giveaways g WHERE g.guild_id = ? AND g.status = 'running' ORDER BY g.ends_at`, int64(r.guildID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	giveaways := []giveawayJSON{}
	for rows.Next() {
		var g giveawayJSON
		var ends, channel, msg int64
		if err := rows.Scan(&g.ID, &g.Prize, &g.Winners, &ends, &channel, &msg, &g.Entries); err != nil {
			return nil, err
		}
		ch := snowflake.ID(channel)
		g.EndsAt, g.Channel = time.Unix(ends, 0), s.channelName(ch)
		g.URL = "https://discord.com/channels/" + r.guildID.String() + "/" + ch.String() + "/" + snowflake.ID(msg).String()
		giveaways = append(giveaways, g)
	}
	return map[string]any{"events": upcoming, "giveaways": giveaways}, rows.Err()
}
