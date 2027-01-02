package web

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/guildcfg"
)

type channelJSON struct {
	ID   snowflake.ID `json:"id"`
	Name string       `json:"name"`
}

type roleJSON struct {
	ID         snowflake.ID `json:"id"`
	Name       string       `json:"name"`
	Color      int          `json:"color"`
	Assignable bool         `json:"assignable"` // the signed-in member may have the bot give it out
}

func (s *Server) getSettings(r *request) (any, error) {
	cfg, err := s.app.Settings.Get(r.Context(), r.guildID)
	if err != nil {
		return nil, err
	}
	caches := s.app.Client.Caches
	var channels []discord.GuildChannel
	for ch := range caches.ChannelsForGuild(r.guildID) {
		if isTextChannel(ch) {
			channels = append(channels, ch)
		}
	}
	slices.SortFunc(channels, func(a, b discord.GuildChannel) int { return strings.Compare(a.Name(), b.Name()) })
	outChannels := make([]channelJSON, len(channels))
	for i, ch := range channels {
		outChannels[i] = channelJSON{ch.ID(), ch.Name()}
	}

	var roles []discord.Role
	for role := range caches.Roles(r.guildID) {
		if role.ID != r.guildID { // @everyone
			roles = append(roles, role)
		}
	}
	slices.SortFunc(roles, func(a, b discord.Role) int { return b.Position - a.Position })
	outRoles := make([]roleJSON, len(roles))
	for i, role := range roles {
		outRoles[i] = roleJSON{role.ID, role.Name, role.Color, app.CheckGrantable(s.app.Client, r.guildID, r.member.Member, role.ID) == nil}
	}
	return map[string]any{
		"settings": cfg, "channels": outChannels, "roles": outRoles, "timezones": app.Timezones(),
		"defaults": map[string]any{
			"welcome_message": guildcfg.DefaultWelcomeMessage, "goodbye_message": guildcfg.DefaultGoodbyeMessage,
			"starboard_emoji": guildcfg.DefaultStarboardEmoji, "starboard_threshold": guildcfg.DefaultStarboardThreshold,
			"warn_timeout_minutes": guildcfg.DefaultWarnTimeoutMinutes,
		},
	}, nil
}

func isTextChannel(ch discord.GuildChannel) bool {
	return ch.Type() == discord.ChannelTypeGuildText || ch.Type() == discord.ChannelTypeGuildNews
}

// updateSettings applies a partial settings document: only the fields present are changed.
func (s *Server) updateSettings(r *request) (any, error) {
	var patch map[string]json.RawMessage
	if err := r.decode(&patch); err != nil {
		return nil, err
	}
	var invalid error
	cfg, err := s.app.Settings.Update(r.Context(), r.guildID, func(cur *guildcfg.Settings) {
		// Update always persists, so only hand it the new settings if they are valid.
		next, err := applyPatch(*cur, patch)
		if err == nil {
			err = s.validateSettings(r.guildID, r.member.Member, *cur, next)
		}
		if invalid = err; err == nil {
			*cur = next
		}
	})
	if invalid != nil {
		return nil, invalid
	}
	if err != nil {
		return nil, err
	}
	s.audit(r, "settings changed", slog.Any("fields", slices.Sorted(maps.Keys(patch))))
	return map[string]any{"settings": cfg}, nil
}

func applyPatch(cur guildcfg.Settings, patch map[string]json.RawMessage) (guildcfg.Settings, error) {
	next := cur
	// JSON decoding reuses slices and merges maps, which would modify cur: start these from scratch.
	if _, ok := patch["auto_roles"]; ok {
		next.AutoRoles = nil
	}
	if _, ok := patch["level_rewards"]; ok {
		next.LevelRewards = nil
	}
	data, err := json.Marshal(patch)
	if err != nil {
		return cur, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&next); err != nil {
		return cur, app.Errorf("Some settings have an invalid value.")
	}
	if next.WarnTimeoutAt > 0 && next.WarnTimeoutMinutes == 0 {
		next.WarnTimeoutMinutes = guildcfg.DefaultWarnTimeoutMinutes // what the empty field shows
	}
	next.Timezone = strings.TrimSpace(next.Timezone)
	next.StarboardEmoji = strings.TrimSpace(next.StarboardEmoji)
	return next, nil
}

// validateSettings applies the limits /config enforces. Channels and roles are only checked when they
// change, so one that was deleted meanwhile doesn't block saving everything else.
func (s *Server) validateSettings(guildID snowflake.ID, member discord.Member, old, cfg guildcfg.Settings) error {
	if cfg.Timezone != "" && !app.ValidTimezone(cfg.Timezone) {
		return app.Errorf("Unknown timezone %q.", cfg.Timezone)
	}
	if len([]rune(cfg.WelcomeMessage)) > 1500 || len([]rune(cfg.GoodbyeMessage)) > 1500 {
		return app.Errorf("Welcome and goodbye messages are limited to 1500 characters.")
	}
	if cfg.WarnTimeoutAt < 0 || cfg.WarnBanAt < 0 || cfg.WarnTimeoutAt > 1000 || cfg.WarnBanAt > 1000 {
		return app.Errorf("Warning limits must be between 0 and 1000.")
	}
	if cfg.WarnTimeoutAt > 0 && (cfg.WarnTimeoutMinutes < 1 || cfg.WarnTimeoutMinutes > 40320) {
		return app.Errorf("The timeout must last between 1 and 40320 minutes (28 days).")
	}
	if cfg.WarnBanAt > 0 && cfg.WarnTimeoutAt >= cfg.WarnBanAt {
		return app.Errorf("The timeout must come at fewer warnings than the ban.")
	}
	if cfg.StarboardThreshold < 0 || cfg.StarboardThreshold > 100 {
		return app.Errorf("The starboard needs between 1 and 100 reactions.")
	}
	if cfg.StarboardEmoji != "" {
		if _, ok := app.ParseEmoji(cfg.StarboardEmoji); !ok {
			return app.Errorf("That isn't a valid starboard emoji.")
		}
	}

	if cfg.AutomodSpam && !old.AutomodSpam || cfg.AutomodInvites && !old.AutomodInvites {
		if err := app.CheckCanRemove(s.app.Client, guildID); err != nil {
			return err
		}
	}

	for _, c := range [][2]snowflake.ID{
		{old.ModLogChannel, cfg.ModLogChannel}, {old.MemberLogChannel, cfg.MemberLogChannel}, {old.WelcomeChannel, cfg.WelcomeChannel}, {old.StarboardChannel, cfg.StarboardChannel},
		{old.LevelUpChannel, cfg.LevelUpChannel}, {old.TicketLogChannel, cfg.TicketLogChannel}, {old.BirthdayChannel, cfg.BirthdayChannel},
	} {
		if c[1] == 0 || c[1] == c[0] {
			continue
		}
		if ch, ok := s.app.Client.Caches.Channel(c[1]); !ok || ch.GuildID() != guildID || !isTextChannel(ch) {
			return app.Errorf("Pick a text channel from this server.")
		}
		if err := app.CheckPostable(s.app.Client, guildID, c[1]); err != nil {
			return err
		}
	}

	// Roles that only identify people.
	for _, c := range [][2]snowflake.ID{{old.TicketSupportRole, cfg.TicketSupportRole}, {old.DJRole, cfg.DJRole}} {
		if c[1] == 0 || c[1] == c[0] {
			continue
		}
		if _, ok := s.app.Client.Caches.Role(guildID, c[1]); !ok || c[1] == guildID {
			return app.Errorf("Pick a role from this server.")
		}
	}
	// Roles the bot hands out.
	given := []snowflake.ID{}
	for _, c := range [][2]snowflake.ID{{old.VerifyRole, cfg.VerifyRole}, {old.BirthdayRole, cfg.BirthdayRole}} {
		if c[1] != 0 && c[1] != c[0] {
			given = append(given, c[1])
		}
	}
	for i, id := range cfg.AutoRoles {
		if slices.Contains(cfg.AutoRoles[:i], id) {
			return app.Errorf("An auto role is listed twice.")
		}
		if !slices.Contains(old.AutoRoles, id) {
			given = append(given, id)
		}
	}
	for level, id := range cfg.LevelRewards {
		if level < 1 || level > 500 {
			return app.Errorf("Reward levels must be between 1 and 500.")
		}
		if old.LevelRewards[level] != id {
			given = append(given, id)
		}
	}
	for _, id := range given {
		if err := app.CheckGrantable(s.app.Client, guildID, member, id); err != nil {
			return err
		}
	}
	return nil
}
