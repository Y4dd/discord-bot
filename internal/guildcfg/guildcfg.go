// Package guildcfg stores per-guild settings as a JSON document with an in-memory cache.
package guildcfg

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/disgoorg/snowflake/v2"
)

// Settings is the per-guild configuration. Zero values mean "not configured".
// Add new fields freely: they are stored as JSON, so no migration is needed.
type Settings struct {
	// Timezone is the server's default IANA timezone (events, reminders, birthdays). Empty = UTC.
	Timezone string `json:"timezone,omitempty"`

	// Moderation
	ModLogChannel snowflake.ID `json:"mod_log_channel,omitempty"`
	// MemberLogChannel gets a message for everyone who joins or leaves.
	MemberLogChannel snowflake.ID `json:"member_log_channel,omitempty"`
	// Warn escalation: at WarnTimeoutAt active warnings, time out for WarnTimeoutMinutes; at WarnBanAt, ban. 0 disables.
	WarnTimeoutAt      int `json:"warn_timeout_at,omitempty"`
	WarnTimeoutMinutes int `json:"warn_timeout_minutes,omitempty"`
	WarnBanAt          int `json:"warn_ban_at,omitempty"`

	// Automod removes these messages and warns their author.
	AutomodSpam    bool `json:"automod_spam,omitempty"`
	AutomodInvites bool `json:"automod_invites,omitempty"` // to other servers

	// Onboarding
	WelcomeChannel snowflake.ID   `json:"welcome_channel,omitempty"`
	WelcomeMessage string         `json:"welcome_message,omitempty"`
	GoodbyeMessage string         `json:"goodbye_message,omitempty"`
	AutoRoles      []snowflake.ID `json:"auto_roles,omitempty"`
	VerifyRole     snowflake.ID   `json:"verify_role,omitempty"`

	// Engagement
	StarboardChannel   snowflake.ID         `json:"starboard_channel,omitempty"`
	StarboardEmoji     string               `json:"starboard_emoji,omitempty"`
	StarboardThreshold int                  `json:"starboard_threshold,omitempty"`
	LevelingEnabled    bool                 `json:"leveling_enabled,omitempty"`
	LevelUpChannel     snowflake.ID         `json:"level_up_channel,omitempty"`
	LevelRewards       map[int]snowflake.ID `json:"level_rewards,omitempty"`

	// Utility
	TicketSupportRole snowflake.ID `json:"ticket_support_role,omitempty"`
	TicketLogChannel  snowflake.ID `json:"ticket_log_channel,omitempty"`
	BirthdayChannel   snowflake.ID `json:"birthday_channel,omitempty"`
	BirthdayRole      snowflake.ID `json:"birthday_role,omitempty"`

	// Music
	// DJRole limits music to that role and admins. Everyone can use music while it is unset.
	DJRole snowflake.ID `json:"dj_role,omitempty"`
	// MusicOpen lets everyone use music even though there is a DJ role (DJs still curate server playlists).
	MusicOpen bool `json:"music_open,omitempty"`
}

const (
	DefaultWarnTimeoutMinutes = 60
	DefaultStarboardEmoji     = "⭐"
	DefaultStarboardThreshold = 3
	DefaultWelcomeMessage     = "Welcome to **{server}**, {user}! You are member #{count}."
	DefaultGoodbyeMessage     = "**{username}** has left the server."
)

// Loc returns the server's default timezone (UTC if unset or invalid).
func (s Settings) Loc() *time.Location {
	if s.Timezone == "" {
		return time.UTC
	}
	if loc, err := time.LoadLocation(s.Timezone); err == nil {
		return loc
	}
	return time.UTC
}

// TZName returns the server's timezone name, defaulting to "UTC".
func (s Settings) TZName() string {
	if s.Loc() == time.UTC {
		return "UTC"
	}
	return s.Timezone
}

func (s Settings) StarEmoji() string {
	if s.StarboardEmoji == "" {
		return DefaultStarboardEmoji
	}
	return s.StarboardEmoji
}

func (s Settings) StarThreshold() int {
	if s.StarboardThreshold <= 0 {
		return DefaultStarboardThreshold
	}
	return s.StarboardThreshold
}

type Store struct {
	db    *sql.DB
	mu    sync.Mutex
	cache map[snowflake.ID]Settings
}

func NewStore(db *sql.DB) *Store {
	return &Store{db: db, cache: map[snowflake.ID]Settings{}}
}

// Get returns the guild's settings (zero Settings if none saved).
func (s *Store) Get(ctx context.Context, guildID snowflake.ID) (Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load(ctx, guildID)
}

func (s *Store) load(ctx context.Context, guildID snowflake.ID) (Settings, error) {
	if cfg, ok := s.cache[guildID]; ok {
		return cfg.Clone(), nil
	}
	var data string
	err := s.db.QueryRowContext(ctx, `SELECT data FROM guild_settings WHERE guild_id = ?`, int64(guildID)).Scan(&data)
	var cfg Settings
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return cfg, err
	default:
		if err := json.Unmarshal([]byte(data), &cfg); err != nil {
			return cfg, err
		}
	}
	s.cache[guildID] = cfg
	return cfg.Clone(), nil
}

// Update atomically applies fn to the guild's settings and persists the result.
func (s *Store) Update(ctx context.Context, guildID snowflake.ID, fn func(*Settings)) (Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.load(ctx, guildID)
	if err != nil {
		return cfg, err
	}
	fn(&cfg)
	data, err := json.Marshal(cfg)
	if err != nil {
		return cfg, err
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO guild_settings (guild_id, data) VALUES (?, ?)
		 ON CONFLICT (guild_id) DO UPDATE SET data = excluded.data`, int64(guildID), string(data)); err != nil {
		return cfg, err
	}
	s.cache[guildID] = cfg.Clone()
	return cfg, nil
}

// Forget clears the settings that refer to a channel or role that is gone, and describes what that changes.
func (s *Settings) Forget(gone func(snowflake.ID) bool) []string {
	var changes []string
	for _, f := range []struct {
		id      *snowflake.ID
		changes string
	}{
		{&s.ModLogChannel, "The mod log is off."},
		{&s.MemberLogChannel, "The join and leave log is off."},
		{&s.WelcomeChannel, "Welcome and goodbye messages are off."},
		{&s.StarboardChannel, "The starboard is off."},
		{&s.LevelUpChannel, "Level-ups are announced where they happen."},
		{&s.TicketLogChannel, "Transcripts of closed tickets aren't posted."},
		{&s.BirthdayChannel, "Birthday announcements are off."},
		{&s.VerifyRole, "The verification button doesn't work."},
		{&s.TicketSupportRole, "Nobody can open tickets."},
		{&s.BirthdayRole, "There is no birthday role."},
		{&s.DJRole, "Everyone can use music."},
	} {
		if *f.id != 0 && gone(*f.id) {
			*f.id = 0
			changes = append(changes, f.changes)
		}
	}
	if n := len(s.AutoRoles); n > 0 {
		if s.AutoRoles = slices.DeleteFunc(s.AutoRoles, gone); len(s.AutoRoles) < n {
			changes = append(changes, "New members no longer get the deleted role.")
		}
	}
	if n := len(s.LevelRewards); n > 0 {
		maps.DeleteFunc(s.LevelRewards, func(_ int, role snowflake.ID) bool { return gone(role) })
		if len(s.LevelRewards) < n {
			changes = append(changes, "The deleted role is no longer a level reward.")
		}
	}
	return changes
}

// Clone deep-copies the reference-typed fields, so changing the copy leaves s alone.
func (s Settings) Clone() Settings {
	if s.AutoRoles != nil {
		s.AutoRoles = append([]snowflake.ID(nil), s.AutoRoles...)
	}
	if s.LevelRewards != nil {
		m := make(map[int]snowflake.ID, len(s.LevelRewards))
		for k, v := range s.LevelRewards {
			m[k] = v
		}
		s.LevelRewards = m
	}
	return s
}
