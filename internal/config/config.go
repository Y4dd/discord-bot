// Package config loads process-wide configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/disgoorg/snowflake/v2"
)

type Config struct {
	DiscordToken string
	// DevGuildID, when set, registers commands to this guild only (instant updates during development).
	DevGuildID snowflake.ID
	DBPath     string
	LogLevel   slog.Level

	SpotifyClientID     string
	SpotifyClientSecret string

	// SeerrSocket and RequestUserIDs turn on /request for those Discord users.
	SeerrSocket    string
	RequestUserIDs []snowflake.ID

	YtDlpPath  string
	FFmpegPath string
}

func Load() (Config, error) {
	c := Config{
		DiscordToken:        os.Getenv("DISCORD_TOKEN"),
		DBPath:              getenv("DB_PATH", "bot.db"),
		SpotifyClientID:     os.Getenv("SPOTIFY_CLIENT_ID"),
		SpotifyClientSecret: os.Getenv("SPOTIFY_CLIENT_SECRET"),
		SeerrSocket:         os.Getenv("SEERR_SOCKET"),
		YtDlpPath:           getenv("YTDLP_PATH", "yt-dlp"),
		FFmpegPath:          getenv("FFMPEG_PATH", "ffmpeg"),
	}
	if c.DiscordToken == "" {
		return c, errors.New("DISCORD_TOKEN is required")
	}
	if v := os.Getenv("DEV_GUILD_ID"); v != "" {
		id, err := snowflake.Parse(v)
		if err != nil {
			return c, fmt.Errorf("invalid DEV_GUILD_ID: %w", err)
		}
		c.DevGuildID = id
	}
	for _, v := range strings.Fields(strings.ReplaceAll(os.Getenv("REQUEST_USER_IDS"), ",", " ")) {
		id, err := snowflake.Parse(v)
		if err != nil {
			return c, fmt.Errorf("invalid REQUEST_USER_IDS: %w", err)
		}
		c.RequestUserIDs = append(c.RequestUserIDs, id)
	}
	switch strings.ToLower(getenv("LOG_LEVEL", "info")) {
	case "debug":
		c.LogLevel = slog.LevelDebug
	case "warn":
		c.LogLevel = slog.LevelWarn
	case "error":
		c.LogLevel = slog.LevelError
	default:
		c.LogLevel = slog.LevelInfo
	}
	return c, nil
}

func (c Config) SpotifyEnabled() bool {
	return c.SpotifyClientID != "" && c.SpotifyClientSecret != ""
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
