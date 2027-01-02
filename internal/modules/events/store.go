package events

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/snowflake/v2"
)

const (
	StatusActive    = "active"
	StatusEnded     = "ended"
	StatusCancelled = "cancelled"
)

type Series struct {
	ID              int64
	GuildID         snowflake.ID
	Name            string
	Description     string
	ChannelID       snowflake.ID
	Location        string
	Duration        time.Duration
	RRule           string
	TZ              string
	DTStart         time.Time
	NextStart       time.Time
	Slot            time.Time // when the rule puts this occurrence; NextStart differs if someone moved it in Discord
	DiscordEventID  snowflake.ID
	AnnounceChannel snowflake.ID
	PingRole        snowflake.ID
	Reminders       []int // minutes before start
	CreatorID       snowflake.ID
	Status          string
}

func (s *Series) Loc() *time.Location {
	if loc, err := time.LoadLocation(s.TZ); err == nil {
		return loc
	}
	return time.UTC
}

// DTStartLocal is the series anchor in its own timezone (required for correct recurrence).
func (s *Series) DTStartLocal() time.Time { return s.DTStart.In(s.Loc()) }

func (s *Series) NextEnd() time.Time { return s.NextStart.Add(s.Duration) }

type Store struct{ db *sql.DB }

func NewStore(db *sql.DB) *Store { return &Store{db: db} }

func (st *Store) Create(ctx context.Context, s *Series) error {
	s.Slot = s.NextStart
	res, err := st.db.ExecContext(ctx,
		`INSERT INTO event_series (guild_id, name, description, channel_id, location, duration_s, rrule, tz, dtstart,
		   next_start, discord_event_id, announce_channel_id, ping_role_id, reminders, creator_id, status, created_at, slot)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		int64(s.GuildID), s.Name, s.Description, int64(s.ChannelID), s.Location, int64(s.Duration.Seconds()), s.RRule, s.TZ,
		s.DTStart.Unix(), s.NextStart.Unix(), int64(s.DiscordEventID), int64(s.AnnounceChannel), int64(s.PingRole),
		joinInts(s.Reminders), int64(s.CreatorID), StatusActive, time.Now().Unix(), s.Slot.Unix())
	if err != nil {
		return err
	}
	s.ID, _ = res.LastInsertId()
	s.Status = StatusActive
	return nil
}

func (st *Store) Delete(ctx context.Context, id int64) error {
	_, err := st.db.ExecContext(ctx, `DELETE FROM event_series WHERE id = ?`, id)
	return err
}

func (st *Store) Save(ctx context.Context, s *Series) error {
	_, err := st.db.ExecContext(ctx,
		`UPDATE event_series SET name = ?, description = ?, channel_id = ?, location = ?, duration_s = ?, rrule = ?, dtstart = ?, next_start = ?, slot = ?,
		   discord_event_id = ?, announce_channel_id = ?, ping_role_id = ?, reminders = ?, status = ? WHERE id = ?`,
		s.Name, s.Description, int64(s.ChannelID), s.Location, int64(s.Duration.Seconds()), s.RRule, s.DTStart.Unix(), s.NextStart.Unix(), s.Slot.Unix(),
		int64(s.DiscordEventID), int64(s.AnnounceChannel), int64(s.PingRole), joinInts(s.Reminders), s.Status, s.ID)
	return err
}

func (st *Store) Get(ctx context.Context, id int64) (*Series, error) {
	list, err := st.query(ctx, ` WHERE id = ?`, id)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

// ByDiscordEvent finds the active series whose current occurrence is the given Discord event.
func (st *Store) ByDiscordEvent(ctx context.Context, guildID, eventID snowflake.ID) (*Series, error) {
	list, err := st.query(ctx, ` WHERE guild_id = ? AND discord_event_id = ? AND status = 'active'`, int64(guildID), int64(eventID))
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

// MoveRSVPs keeps everyone's answer when an occurrence gets a new start time.
func (st *Store) MoveRSVPs(ctx context.Context, seriesID int64, from, to time.Time) error {
	_, err := st.db.ExecContext(ctx, `UPDATE OR REPLACE event_rsvps SET occurrence = ? WHERE series_id = ? AND occurrence = ?`,
		to.Unix(), seriesID, from.Unix())
	return err
}

// GetInGuild loads a series only if it belongs to guildID.
func (st *Store) GetInGuild(ctx context.Context, guildID snowflake.ID, id int64) (*Series, error) {
	s, err := st.Get(ctx, id)
	if err != nil || s == nil || s.GuildID != guildID {
		return nil, err
	}
	return s, nil
}

func (st *Store) Active(ctx context.Context, guildID snowflake.ID) ([]Series, error) {
	return st.query(ctx, ` WHERE guild_id = ? AND status = 'active' ORDER BY next_start`, int64(guildID))
}

func (st *Store) SetRSVP(ctx context.Context, seriesID int64, occurrence time.Time, userID snowflake.ID, status string) error {
	_, err := st.db.ExecContext(ctx,
		`INSERT INTO event_rsvps (series_id, occurrence, user_id, status) VALUES (?, ?, ?, ?)
		 ON CONFLICT (series_id, occurrence, user_id) DO UPDATE SET status = excluded.status`,
		seriesID, occurrence.Unix(), int64(userID), status)
	return err
}

// RSVPs returns user IDs grouped by status for one occurrence.
func (st *Store) RSVPs(ctx context.Context, seriesID int64, occurrence time.Time) (map[string][]snowflake.ID, error) {
	rows, err := st.db.QueryContext(ctx,
		`SELECT user_id, status FROM event_rsvps WHERE series_id = ? AND occurrence = ? ORDER BY rowid`, seriesID, occurrence.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]snowflake.ID{}
	for rows.Next() {
		var (
			uid    int64
			status string
		)
		if err := rows.Scan(&uid, &status); err != nil {
			return nil, err
		}
		out[status] = append(out[status], snowflake.ID(uid))
	}
	return out, rows.Err()
}

// Stuck lists events that are still active but have nothing scheduled, because moving on to the next occurrence
// failed until the scheduler gave up.
func (st *Store) Stuck(ctx context.Context) ([]Series, error) {
	return st.query(ctx, ` WHERE status = ? AND NOT EXISTS
		(SELECT 1 FROM jobs WHERE jobs.key = 'event:' || event_series.id || ':end' AND jobs.status != 'failed')`, StatusActive)
}

func (st *Store) query(ctx context.Context, where string, args ...any) ([]Series, error) {
	rows, err := st.db.QueryContext(ctx,
		`SELECT id, guild_id, name, description, channel_id, location, duration_s, rrule, tz, dtstart, next_start,
		   discord_event_id, announce_channel_id, ping_role_id, reminders, creator_id, status, slot FROM event_series`+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Series
	for rows.Next() {
		var (
			s                                      Series
			guild, channel, devent, announce, role int64
			creator, dur, dtstart, next, slot      int64
			reminders                              string
		)
		if err := rows.Scan(&s.ID, &guild, &s.Name, &s.Description, &channel, &s.Location, &dur, &s.RRule, &s.TZ,
			&dtstart, &next, &devent, &announce, &role, &reminders, &creator, &s.Status, &slot); err != nil {
			return nil, err
		}
		s.GuildID, s.ChannelID, s.DiscordEventID = snowflake.ID(guild), snowflake.ID(channel), snowflake.ID(devent)
		s.AnnounceChannel, s.PingRole, s.CreatorID = snowflake.ID(announce), snowflake.ID(role), snowflake.ID(creator)
		s.Duration = time.Duration(dur) * time.Second
		s.DTStart, s.NextStart, s.Slot = time.Unix(dtstart, 0), time.Unix(next, 0), time.Unix(slot, 0)
		s.Reminders = parseInts(reminders)
		out = append(out, s)
	}
	return out, rows.Err()
}

func joinInts(v []int) string {
	parts := make([]string, len(v))
	for i, n := range v {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ",")
}

func parseInts(s string) []int {
	var out []int
	for _, p := range strings.Split(s, ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(p)); err == nil && n > 0 {
			out = append(out, n)
		}
	}
	return out
}

const maxReminders = 10 // more could make the event's message too long for Discord

// ParseReminders parses "1d, 1h, 15m" into minutes-before-start values.
func ParseReminders(s string, parse func(string) (time.Duration, error)) ([]int, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" || s == "none" || s == "off" {
		return nil, nil
	}
	parts := strings.Split(s, ",")
	if len(parts) > maxReminders {
		return nil, fmt.Errorf("an event can have at most %d", maxReminders)
	}
	var out []int
	for _, p := range parts {
		d, err := parse(strings.TrimSpace(p))
		if err != nil {
			return nil, err
		}
		if d < time.Minute {
			return nil, errors.New("reminders must be at least 1 minute before the event")
		}
		out = append(out, int(d.Minutes()))
	}
	return out, nil
}
