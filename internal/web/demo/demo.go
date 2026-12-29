// Package demo runs the dashboard against made-up servers: no Discord connection, token or audio.
// It backs the preview (cmd/preview) and the web tests, and is never part of the bot binary.
package demo

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/disgoorg/disgo"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/discord-bot/internal/app"
	"github.com/Y4dd/discord-bot/internal/config"
	"github.com/Y4dd/discord-bot/internal/db"
	"github.com/Y4dd/discord-bot/internal/guildcfg"
	"github.com/Y4dd/discord-bot/internal/modules/events"
	"github.com/Y4dd/discord-bot/internal/modules/moderation"
	"github.com/Y4dd/discord-bot/internal/modules/music"
	"github.com/Y4dd/discord-bot/internal/usercfg"
	"github.com/Y4dd/discord-bot/internal/web"
)

const (
	BotID snowflake.ID = 100000000000000001

	Guild      snowflake.ID = 200000000000000001 // Owner and Member are in it
	OtherGuild snowflake.ID = 200000000000000002 // only Owner is

	Owner    snowflake.ID = 300000000000000001 // owns both servers, in voice
	Member   snowflake.ID = 300000000000000002 // no special permissions, not in voice
	DJ       snowflake.ID = 300000000000000003 // has the DJ role, in voice
	Stranger snowflake.ID = 300000000000000009 // in no server

	General snowflake.ID = 400000000000000001
	ModLog  snowflake.ID = 400000000000000002
	Lounge  snowflake.ID = 400000000000000010 // voice

	DJRole    snowflake.ID = 500000000000000001
	HighRole  snowflake.ID = 500000000000000002 // above the bot's role
	Regular   snowflake.ID = 500000000000000003
	botRoleID snowflake.ID = 500000000000000004
)

var people = map[snowflake.ID]string{
	BotID: "Bot", Owner: "Robin", Member: "Sam", DJ: "Noor", Stranger: "Stranger",
	300000000000000004: "Kit", 300000000000000005: "Ash", 300000000000000006: "Juno", 300000000000000007: "Wren",
}

type Env struct {
	App    *app.App
	Music  *music.Module
	Server *web.Server
}

// New builds the demo environment, storing its files in dir.
func New(ctx context.Context, dir string, logger *slog.Logger) (*Env, error) {
	ytdlp := filepath.Join(dir, "yt-dlp")
	if err := os.WriteFile(ytdlp, []byte(fakeYtDlp), 0o755); err != nil {
		return nil, err
	}
	conn, err := db.Open(ctx, filepath.Join(dir, "demo.db"))
	if err != nil {
		return nil, err
	}
	context.AfterFunc(ctx, func() { conn.Close() })

	token := base64.RawStdEncoding.EncodeToString([]byte(BotID.String())) + ".demo.demo"
	client, err := disgo.New(token,
		bot.WithLogger(logger),
		bot.WithRestClientConfigOpts(rest.WithHTTPClient(&http.Client{Transport: roundTripper(fakeDiscord)})),
		bot.WithCacheConfigOpts(cache.WithCaches(cache.FlagsAll)),
	)
	if err != nil {
		return nil, err
	}
	seedCaches(client.Caches)

	a := &app.App{
		Client: client, DB: conn, Settings: guildcfg.NewStore(conn), Users: usercfg.NewStore(conn), Logger: logger,
		Config: config.Config{YtDlpPath: ytdlp, WebURL: "http://localhost:8090", DiscordClientSecret: "demo"},
	}
	m := music.New(a)
	m.UseSilentAudio()
	return &Env{App: a, Music: m, Server: web.New(a, m)}, nil
}

// fakeYtDlp answers any lookup with a track named after what was asked for.
const fakeYtDlp = `#!/bin/sh
for last; do :; done
title=$(printf '%s' "$last" | sed 's/^ytsearch1://' | tr -d '"\\')
printf '{"title":"%s","webpage_url":"https://www.youtube.com/watch?v=demo","duration":214}' "$title"
`

func user(id snowflake.ID) discord.User {
	name := people[id]
	return discord.User{ID: id, Username: strings.ToLower(name), GlobalName: &name, Bot: id == BotID}
}

func member(guildID, id snowflake.ID) (discord.Member, bool) {
	_, known := people[id]
	if !known || id == Stranger || (guildID == OtherGuild && id != Owner && id != BotID) {
		return discord.Member{}, false
	}
	m := discord.Member{GuildID: guildID, User: user(id), JoinedAt: ptr(time.Now().AddDate(-1, 0, 0))}
	if guildID == Guild {
		switch id {
		case DJ:
			m.RoleIDs = []snowflake.ID{DJRole}
		case BotID:
			m.RoleIDs = []snowflake.ID{botRoleID}
		}
	}
	return m, true
}

func ptr[T any](v T) *T { return &v }

func seedCaches(c cache.Caches) {
	c.SetSelfUser(discord.OAuth2User{User: user(BotID)})
	for id, name := range map[snowflake.ID]string{Guild: "Night Shift", OtherGuild: "Book Club"} {
		c.AddGuild(discord.CacheGuild{Guild: discord.Guild{ID: id, Name: name, OwnerID: Owner}, MemberCount: 24})
		c.AddRole(discord.Role{ID: id, GuildID: id, Name: "@everyone", Permissions: discord.PermissionViewChannel | discord.PermissionSendMessages})
	}
	for i, r := range []discord.Role{
		{ID: Regular, Name: "Regular", Color: 0x3BA55D},
		{ID: DJRole, Name: "DJ", Color: 0xD9822B},
		{ID: botRoleID, Name: "Bot", Managed: true, Permissions: discord.PermissionAdministrator},
		{ID: HighRole, Name: "Staff", Color: 0x5865F2, Permissions: discord.PermissionManageGuild},
	} {
		r.GuildID, r.Position = Guild, i+1
		c.AddRole(r)
	}
	for _, ch := range []struct {
		id   snowflake.ID
		name string
		typ  int
	}{{General, "general", 0}, {ModLog, "mod-log", 0}, {400000000000000003, "welcome", 0}, {400000000000000004, "starboard", 0}, {Lounge, "Lounge", 2}} {
		var u discord.UnmarshalChannel
		if err := json.Unmarshal(fmt.Appendf(nil, `{"id":"%d","guild_id":"%d","name":%q,"type":%d}`, ch.id, Guild, ch.name, ch.typ), &u); err != nil {
			panic(err)
		}
		c.AddChannel(u.Channel.(discord.GuildChannel))
	}
	bot, _ := member(Guild, BotID)
	c.AddMember(bot)
	for _, id := range []snowflake.ID{Owner, DJ} {
		c.AddVoiceState(discord.VoiceState{GuildID: Guild, ChannelID: ptr(Lounge), UserID: id})
	}
}

// ---- fake Discord REST API ----

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func fakeDiscord(r *http.Request) (*http.Response, error) {
	reply := func(status int, v any) (*http.Response, error) {
		body, err := json.Marshal(v)
		return &http.Response{StatusCode: status, Status: http.StatusText(status), Request: r,
			Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(body))}, err
	}
	notFound := map[string]any{"code": 10007, "message": "Unknown Member"}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")[2:] // drop /api/vN
	id := func(i int) snowflake.ID { v, _ := snowflake.Parse(parts[i]); return v }
	switch {
	case len(parts) == 4 && parts[0] == "guilds" && parts[2] == "members":
		if m, ok := member(id(1), id(3)); ok {
			return reply(200, m)
		}
	case len(parts) == 2 && parts[0] == "oauth2" && parts[1] == "token":
		// The demo "code" is the ID of the user signing in.
		_ = r.ParseForm()
		return reply(200, map[string]any{"access_token": r.Form.Get("code"), "token_type": "Bearer", "expires_in": 3600, "scope": "identify"})
	case len(parts) == 2 && parts[0] == "users" && parts[1] == "@me":
		uid, _ := snowflake.Parse(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		return reply(200, user(uid))
	case len(parts) == 2 && parts[0] == "users":
		if _, ok := people[id(1)]; ok {
			return reply(200, user(id(1)))
		}
	}
	return reply(404, notFound)
}

// ---- sample content ----

// Seed fills the main server with sample content.
func (e *Env) Seed(ctx context.Context) error {
	if _, err := e.App.Settings.Update(ctx, Guild, func(s *guildcfg.Settings) {
		s.Timezone, s.LevelingEnabled, s.DJRole, s.ModLogChannel = "Europe/London", true, DJRole, ModLog
		s.WarnTimeoutAt, s.WarnTimeoutMinutes, s.WarnBanAt = 3, 60, 5
		s.LevelRewards = map[int]snowflake.ID{5: Regular}
	}); err != nil {
		return err
	}

	xp := int64(9400)
	for id := range 8 {
		if _, err := e.App.DB.ExecContext(ctx, `INSERT INTO member_xp (guild_id, user_id, xp, messages) VALUES (?, ?, ?, ?)`,
			int64(Guild), int64(Owner)+int64(id), xp, xp/19); err != nil {
			return err
		}
		xp = xp * 7 / 10
	}

	cases := moderation.NewCaseStore(e.App.DB)
	for i, c := range []moderation.Case{
		{Action: moderation.ActionWarn, TargetID: 300000000000000005, Reason: "Spamming links in #general"},
		{Action: moderation.ActionTimeout, TargetID: 300000000000000005, Reason: "Kept going after a warning", Duration: time.Hour},
		{Action: moderation.ActionWarn, TargetID: 300000000000000007, Reason: "Spoilers without tags"},
		{Action: moderation.ActionKick, TargetID: 300000000000000006, Reason: ""},
	} {
		c.GuildID, c.ModeratorID, c.CreatedAt = Guild, Owner, time.Now().Add(-time.Duration(20-5*i)*7*time.Hour)
		if err := cases.Create(ctx, &c); err != nil {
			return err
		}
	}

	evening := time.Now().Truncate(24 * time.Hour).Add(20 * time.Hour)
	store := events.NewStore(e.App.DB)
	for i, s := range []events.Series{
		{Name: "Movie night", Description: "Vote for the film in #general.", ChannelID: Lounge, Duration: 3 * time.Hour, RRule: "FREQ=WEEKLY"},
		{Name: "Meet-up at the climbing gym", Location: "Boulder Hall, West St", Duration: 2 * time.Hour},
	} {
		s.GuildID, s.CreatorID, s.TZ = Guild, Owner, "Europe/London"
		s.DTStart = evening.AddDate(0, 0, 2+5*i)
		s.NextStart = s.DTStart
		if err := store.Create(ctx, &s); err != nil {
			return err
		}
		for _, u := range []snowflake.ID{Owner, DJ, Member} {
			if err := store.SetRSVP(ctx, s.ID, s.NextStart, u, "going"); err != nil {
				return err
			}
		}
	}
	if _, err := e.App.DB.ExecContext(ctx, `INSERT INTO giveaways (guild_id, channel_id, message_id, prize, winners, host_id, ends_at)
		VALUES (?, ?, 1, 'Two concert tickets', 1, ?, ?)`, int64(Guild), int64(General), int64(Owner), time.Now().Add(50*time.Hour).Unix()); err != nil {
		return err
	}

	owner, _ := member(Guild, Owner)
	host := &discord.ResolvedMember{Member: owner, Permissions: discord.PermissionsAll}
	for _, p := range []struct{ scope, name string }{{music.ScopeUser, "Late drive"}, {music.ScopeGuild, "Friday warm-up"}} {
		pl, err := e.Music.CreatePlaylist(ctx, Guild, host, p.scope, p.name)
		if err != nil {
			return err
		}
		if _, err := e.Music.Playlists().Append(ctx, pl.ID, songs(), Owner); err != nil {
			return err
		}
		if p.scope == music.ScopeGuild {
			if _, err := e.Music.PlayPlaylist(ctx, music.PlayRequest{GuildID: Guild, VoiceChannel: Lounge, Member: host}, pl); err != nil {
				return err
			}
		}
	}
	return nil
}

func songs() []music.Track {
	var out []music.Track
	for i, t := range []string{
		"Paper Lanterns - Harbour Lights", "The Quiet Machines - Slow Signal", "Ondine Park - Afterimage", "Tall Ferns - Long Way Round",
		"Mira Solène - Glasshouse (Live at the Old Observatory, with string quartet)", "Copper Tide - Undertow", "Halfmoon Radio - Static Bloom", "Ivy & the Atlas - Northbound",
	} {
		id := fmt.Sprintf("demo%d", i)
		out = append(out, music.Track{Title: t, URL: "https://www.youtube.com/watch?v=" + id, Playable: id,
			Duration: time.Duration(170+i*23) * time.Second, Source: music.SourceYouTube})
	}
	return out
}
