// Package config loads process-wide configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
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

	// OllamaSocket is the Unix socket of an Ollama server. Empty turns the AI commands off.
	OllamaSocket string
	OllamaModel  string

	// The dashboard runs only when DiscordClientSecret is set (sign-in needs it).
	DiscordClientSecret string
	WebAddr             string         // listen address
	WebURL              string         // address people open in their browser
	WebAllowedUsers     []snowflake.ID // empty = anyone who shares a server with the bot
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
		OllamaSocket:        os.Getenv("OLLAMA_SOCKET"),
		OllamaModel:         getenv("OLLAMA_MODEL", "qwen3:4b-instruct"),

		DiscordClientSecret: os.Getenv("DISCORD_CLIENT_SECRET"),
		WebAddr:             getenv("WEB_ADDR", "127.0.0.1:8080"),
		WebURL:              getenv("WEB_URL", "http://localhost:8080"),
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
	if u, err := url.Parse(c.WebURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return c, fmt.Errorf("invalid WEB_URL %q: use e.g. https://bot.example.com", c.WebURL)
	}
	for _, v := range strings.FieldsFunc(os.Getenv("WEB_ALLOWED_USERS"), func(r rune) bool { return r == ',' || r == ' ' }) {
		id, err := snowflake.Parse(v)
		if err != nil {
			return c, fmt.Errorf("invalid WEB_ALLOWED_USERS entry %q: use numeric Discord user IDs", v)
		}
		c.WebAllowedUsers = append(c.WebAllowedUsers, id)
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

func (c Config) WebEnabled() bool { return c.DiscordClientSecret != "" }

func (c Config) SpotifyEnabled() bool {
	return c.SpotifyClientID != "" && c.SpotifyClientSecret != ""
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
