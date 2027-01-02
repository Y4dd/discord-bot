# Jester

A Discord bot you host yourself, for music, events, moderation and community fun. One instance serves any number of
servers, and comes with a web dashboard. Written in Go ([disgo](https://github.com/disgoorg/disgo)), with everything
stored in a single SQLite file.

Add it to a server, run `/setup` and press the button: that's the whole setup. `/help` lists the commands you can use.

## Features

| Area | Commands |
|---|---|
| Moderation | `/warn` `/case history\|show\|reason\|revoke\|clear` `/kick` `/ban` (optionally temporary) `/unban` `/timeout` `/untimeout` `/purge` `/slowmode` `/lock` `/unlock`. Every action gets a numbered case and is posted to the mod log. Warnings can escalate automatically to a timeout or ban. `/config automod` (off at first) removes spam (8 messages in 10 seconds, the same message 4 times in 30 seconds, or 10 mentions in one message) and invites to other servers, and warns whoever posted them. Those warnings count towards the escalation for 30 days; a moderator's count until revoked. Members with Manage Messages are left alone. |
| Music | `/play` (search, or a link from YouTube, SoundCloud, Spotify, Bandcamp, Mixcloud, Twitch or Vimeo) `/skip` `/pause` `/resume` `/stop` `/nowplaying` `/seek` `/loop` `/shuffle` `/volume` and `/queue show\|move\|jump\|remove\|clear\|dedupe` (pick tracks by number or title), plus buttons on the now-playing message. A video link that is part of a playlist or mix queues only the video; add `full-playlist:True` for all of it. The bot leaves when idle or alone. If it leaves on its own or restarts, a button on its goodbye message brings the queue back. Everyone can use music until you limit it to a DJ role with `/config dj`. Controls give feedback on the now-playing message instead of posting chat lines. |
| Playlists | `/playlist create\|list\|show\|play\|add\|add-current\|save-queue\|remove\|rename\|delete`: personal playlists (follow you across servers) and server playlists (curated by DJs/admins). `add` imports whole YouTube/SoundCloud/Spotify playlists (`full-playlist:True` for a video link inside one). The ❤️ Like button saves to your "Liked songs". |
| Events | `/event create` (form) `/event list` `/event info` `/event edit` `/event cancel`. Creates native Discord scheduled events. Pick a repeat from a dropdown (daily, weekdays, weekly, every 2 weeks, monthly by date or weekday, yearly), or pass any RRULE via `custom_repeat`. Start times are typed in the creator's timezone (`/timezone set`, else the server's) and shown to everyone in their own. Includes reminders and RSVP buttons. Events changed or deleted in Discord itself are followed. |
| Onboarding | Welcome/goodbye messages with `{user}` `{username}` `{server}` `{count}` placeholders, auto-roles, and a verification button (`/verify-panel`). `/welcome-test` previews the welcome message. `/config memberlog` (off at first) logs who joins and leaves, with the age of their account and the roles they had. |
| Self-roles | `/rolepanel create\|add\|remove\|delete`: button or dropdown panels, optionally exclusive (one role per panel) |
| Engagement | `/rank` `/leaderboard` `/xp` (XP per message with cooldown, level-up reward roles), starboard (skips private and age-restricted channels), `/giveaway start\|end\|reroll`, `/poll` (native polls) |
| Utility | `/remind me\|list\|cancel`, `/ticket panel\|close\|reopen\|add` (private threads + transcripts), `/birthday set\|remove\|upcoming` (announced at 09:00 server time) |
| Requests | `/request` asks [Seerr](https://github.com/seerr-team/seerr) for a movie or show. Direct message only, and only for the users in `REQUEST_USER_IDS` |
| AI | `/ask`, `/summarize` (up to 100 recent messages in the current channel). Answered by your own Ollama server. Replies are private, and the bot stores no prompts or replies. Tell your members before you turn this on, because `/summarize` sends their messages to that server. |
| Personal | `/timezone set\|show\|clear`: your timezone for typing dates in events and reminders |
| Dashboard | Web app for the queue, playlists, settings, moderation cases, events and leaderboard. See [Dashboard](#dashboard). |
| Setup | `/setup` (recommended settings in one click), `/help`, and for single settings `/config view\|timezone\|modlog\|memberlog\|warn-escalation\|automod\|welcome\|autorole\|verify\|starboard\|leveling\|level-reward\|tickets\|birthdays\|dj` |

## Discord setup

1. Create an application at <https://discord.com/developers/applications> and add a bot.
2. Under **Bot → Privileged Gateway Intents**, enable **Server Members Intent** (welcome messages, auto-roles)
   and **Message Content Intent** (starboard text, ticket transcripts, automod). The bot won't connect without them.
   While you're there, name it Jester and give it a description: members see both on its profile.
3. Invite it with the `bot` and `applications.commands` scopes. Recommended permissions: View Channels, Manage Roles, Manage Channels,
   Kick Members, Ban Members, Moderate Members, Manage Messages, Manage Threads, Create Private Threads,
   Send Messages (and in Threads), Embed Links, Attach Files, Read Message History, Add Reactions, Manage Events,
   Create Events, Connect, Speak. Add Mention Everyone if the ticket support role isn't mentionable, or tickets won't ping it.
4. Move the bot's role **above** any roles it should assign (auto-roles, self-roles, level rewards, verify role).
5. In your server, run `/setup` and press **Use recommended settings**. It only fills in what you haven't configured:
   your timezone, a private `#mod-log`, a 1-hour timeout at 3 warnings, welcome and birthday messages in the server's system
   channel, a `#starboard`, and levels. Undo any of it with `/config`.

Spotify (optional): create an app at <https://developer.spotify.com/dashboard> and set `SPOTIFY_CLIENT_ID` /
`SPOTIFY_CLIENT_SECRET`. Spotify audio can't be streamed, so the bot plays the matching song from YouTube instead.

## Running with Docker (recommended)

```sh
cp .env.example .env   # fill in DISCORD_TOKEN (and optionally DEV_GUILD_ID, Spotify)
docker compose up -d --build
```

The image bundles ffmpeg, yt-dlp, Deno (which yt-dlp needs for YouTube) and libdave. The database is stored
in the `bot-data` volume, and container logs are capped at about 30 MB.

YouTube changes often, so refresh yt-dlp about once a month or when playback breaks. `--no-cache` matters:
a plain rebuild reuses the old download.

```sh
docker compose build --pull --no-cache
docker compose up -d
```

### Backups

The bot snapshots its database once a day into `backups/` next to the database file and keeps the last 7.
Before an update changes the database's layout, it also saves a copy there as `before-upgrade-from-N.db`.
They live in the same volume as the database, so copy them elsewhere now and then:

```sh
docker compose cp bot:/data/backups ./backups
```

To restore one, stop the bot, replace the database (including its `-wal`/`-shm` files) and start it again:

```sh
docker compose stop bot
docker compose run --rm --entrypoint sh bot -c 'ls backups'
docker compose run --rm --entrypoint sh bot -c 'rm -f bot.db-wal bot.db-shm && cp backups/bot-YYYYMMDD-HHMMSS.db bot.db'
docker compose start bot
```

## Dashboard

A web app served by the bot itself: live player with a drag-to-reorder queue, playlists, leaderboard, events,
moderation cases and every `/config` setting. To turn it on:

1. In the [developer portal](https://discord.com/developers/applications), open your app's **OAuth2** page. Under **Redirects** add
   `http://localhost:8080/auth/callback`, then copy the **Client Secret** (reset it if it isn't shown).
2. Put it in `.env` as `DISCORD_CLIENT_SECRET=...` and run `docker compose up -d --build`.
3. Open <http://localhost:8080> on the machine running the bot.

By default only that machine can open it. From elsewhere, either:

- **SSH tunnel** (nothing else to change): `ssh -L 8080:localhost:8080 you@your-server`, then open <http://localhost:8080>.
- **Your own domain**: point an HTTPS reverse proxy (Caddy, nginx, a Cloudflare tunnel) at port 8080, set
  `WEB_URL=https://bot.example.com`, and add `https://bot.example.com/auth/callback` as a redirect.
- **Home network or VPN**: set `WEB_BIND=0.0.0.0` and `WEB_URL=http://<address>:8080`, and add the matching redirect. This is
  unencrypted, so don't use it over the internet.

People sign in with Discord and only see servers they share with the bot. Settings need Manage Server, cases need
Timeout Members, and music follows the same DJ and voice channel rules as the commands. Command permissions customized under
Server Settings → Integrations don't apply here. To keep it to yourself, set `WEB_ALLOWED_USERS` to your Discord user ID.

To look around with made-up data (no token needed): `go run -tags nodave ./cmd/preview`, then open <http://localhost:8090>.

## Running locally

Requirements: Go 1.26, `ffmpeg` (with libopus), [`yt-dlp`](https://github.com/yt-dlp/yt-dlp) and
[Deno](https://deno.com) on `PATH`, plus **libdave**. Discord requires DAVE end-to-end encryption for voice,
and libdave is linked via cgo:

```sh
sh "$(go list -m -f '{{.Dir}}' github.com/disgoorg/godave)/scripts/libdave_install.sh" v1.1.0
export PKG_CONFIG_PATH="$HOME/.local/lib/pkgconfig:$PKG_CONFIG_PATH"

export DISCORD_TOKEN=... DEV_GUILD_ID=...   # or use an .env loader
go run ./cmd/bot
```

The prebuilt libdave needs glibc ≥ 2.38. Without libdave you can still build everything else with
`go build -tags nodave ./cmd/bot`, but voice connections won't work.

Set `DEV_GUILD_ID` while developing: commands then register to that server instantly. If it's unset,
commands register globally, which can take a while to show up.

### Configuration

| Variable | Default | |
|---|---|---|
| `DISCORD_TOKEN` | required | Bot token |
| `DEV_GUILD_ID` | | Register commands to one guild only (`/request` still registers globally, because it is used in DMs) |
| `SPOTIFY_CLIENT_ID` / `SPOTIFY_CLIENT_SECRET` | | Enable Spotify links |
| `SEERR_SOCKET` / `REQUEST_USER_IDS` | | Enable `/request`: Unix socket of a proxy that adds Seerr's API key, and the Discord user IDs allowed to use it |
| `OLLAMA_SOCKET` | | Unix socket of an Ollama server. Enables `/ask` and `/summarize` |
| `OLLAMA_MODEL` | `qwen3:4b-instruct` | Pick a model that doesn't think out loud |
| `DISCORD_CLIENT_SECRET` | | Turns on the [dashboard](#dashboard) |
| `WEB_URL` | `http://localhost:8080` | Address the dashboard is opened at |
| `WEB_ADDR` | `127.0.0.1:8080` (`:8080` in Docker) | Address the dashboard listens on |
| `WEB_ALLOWED_USERS` | | Limit the dashboard to these user IDs (comma-separated) |
| `WEB_BIND` / `WEB_PORT` | `127.0.0.1` / `8080` | Docker: where the dashboard is published on the host |
| `DB_PATH` | `bot.db` | SQLite file |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `YTDLP_PATH` / `FFMPEG_PATH` | `yt-dlp` / `ffmpeg` | Binary locations |

## Development

See [docs/TESTING.md](docs/TESTING.md) for the manual test plan against a real server.

```sh
go test -tags nodave ./...                                      # every command against a fake Discord, and unit tests (no network)
go test -tags "nodave integration" ./internal/modules/music/    # real YouTube/SoundCloud streaming
golangci-lint run                                               # lint and formatting (.golangci.yml)
go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 -tags nodave ./...   # known security holes
```

CI runs all of these except the streaming test, plus the image's build stage, on every pull request and every push to `main`.

### Layout

```
cmd/bot/              entrypoint: config → db → scheduler → client → modules
cmd/preview/          the dashboard with made-up data, for working on it
internal/app/         shared deps (App), Module interface, reply/duration/role helpers
internal/config/      environment config
internal/db/          SQLite + embedded goose migrations
internal/scheduler/   persistent job queue (temp bans, reminders, event occurrences, giveaways, birthdays)
internal/guildcfg/    per-guild settings (JSON document, cached)
internal/dave/        DAVE implementation selection (build tag `nodave`)
internal/modules/     one package per feature
internal/web/         dashboard: JSON API, Discord sign-in, and the browser app in static/ (no build step)
```

To add a feature, create a package under `internal/modules/` that implements `app.Module`
(`Commands` + `Register`). It can also implement `ListenerModule` (gateway events), `JobModule`
(scheduled jobs) or `StarterModule`. Then add it to `internal/modules/modules.go`.
`TestCommandDefinitions` checks every command against Discord's limits.

### How a few things work

- **Scheduler:** anything that must happen later is a row in `jobs`, so it survives restarts. Failed jobs
  retry with backoff. Keys deduplicate jobs, and a job can reschedule itself under its own key.
- **Recurring events:** the bot stores the RRULE and timezone, creates one native scheduled event per
  occurrence, and when an occurrence ends creates the next one (skipping occurrences missed while offline).
  Wall-clock times stay stable across DST changes.
- **Music:** `yt-dlp -o - | ffmpeg` encodes 20ms Opus frames in Ogg. A small Ogg demuxer feeds them to the
  voice connection. Seeking and volume changes restart the pipeline at the current position.
