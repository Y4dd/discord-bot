// Package music streams audio from YouTube, SoundCloud and Spotify (via YouTube search) into voice channels.
package music

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/guildcfg"
)

const queuePageSize = 10

type Module struct {
	app       *app.App
	resolver  *Resolver
	playlists *PlaylistStore

	mu      sync.Mutex
	players map[snowflake.ID]*Player
	joining map[snowflake.ID]bool

	// Replaceable so tests and the dashboard preview can run without Discord voice or yt-dlp.
	newConn    func(guildID snowflake.ID) voice.Conn
	openStream func(ctx context.Context, source string, seek time.Duration, volume int) (*audioStream, error)
}

func New(a *app.App) *Module {
	m := &Module{
		app:       a,
		resolver:  NewResolver(a.Config.YtDlpPath, a.Config.SpotifyClientID, a.Config.SpotifyClientSecret),
		playlists: &PlaylistStore{db: a.DB},
		players:   map[snowflake.ID]*Player{},
		joining:   map[snowflake.ID]bool{},
	}
	m.newConn = func(guildID snowflake.ID) voice.Conn { return a.Client.VoiceManager.CreateConn(guildID) }
	m.openStream = m.startStream
	return m
}

func (m *Module) Name() string { return "music" }

func guildCmd(name, desc string, opts ...discord.ApplicationCommandOption) discord.SlashCommandCreate {
	return discord.SlashCommandCreate{Name: name, Description: desc, Options: opts, Contexts: app.GuildOnly}
}

func (m *Module) Commands() []discord.ApplicationCommandCreate {
	return []discord.ApplicationCommandCreate{
		queueCommand(),
		m.playlistCommand(),
		guildCmd("play", "Play a song or playlist from YouTube, SoundCloud or Spotify, or search YouTube",
			discord.ApplicationCommandOptionString{Name: "query", Description: "URL or search terms", Required: true, MaxLength: app.Ptr(500)},
			discord.ApplicationCommandOptionBool{Name: "next", Description: "Add to the front of the queue"},
			fullPlaylistOpt),
		guildCmd("skip", "Skip the current track"),
		guildCmd("pause", "Pause playback"),
		guildCmd("resume", "Resume playback"),
		guildCmd("stop", "Stop playback, clear the queue and leave"),
		guildCmd("nowplaying", "Show the current track"),
		guildCmd("seek", "Jump to a position in the current track",
			discord.ApplicationCommandOptionString{Name: "position", Description: "e.g. 1:30 or 90", Required: true}),
		guildCmd("loop", "Set loop mode",
			discord.ApplicationCommandOptionString{Name: "mode", Description: "Loop mode", Required: true, Choices: []discord.ApplicationCommandOptionChoiceString{
				{Name: "Off", Value: "off"}, {Name: "Current track", Value: "track"}, {Name: "Whole queue", Value: "queue"},
			}}),
		guildCmd("shuffle", "Shuffle the queue"),
		guildCmd("volume", "Set the volume",
			discord.ApplicationCommandOptionInt{Name: "percent", Description: "0-200", Required: true, MinValue: app.Ptr(0), MaxValue: app.Ptr(200)}),
	}
}

func (m *Module) Register(r handler.Router) {
	r.SlashCommand("/play", m.play)
	r.SlashCommand("/skip", m.control(m.skip))
	r.SlashCommand("/pause", m.control(m.pause(true)))
	r.SlashCommand("/resume", m.control(m.pause(false)))
	r.SlashCommand("/stop", m.control(m.stop))
	r.SlashCommand("/nowplaying", m.nowPlaying)
	r.SlashCommand("/seek", m.control(m.seek))
	r.SlashCommand("/loop", m.control(m.loop))
	r.SlashCommand("/shuffle", m.control(m.shuffle))
	r.SlashCommand("/volume", m.control(m.volume))
	r.ButtonComponent("/music/{action}", m.button)
	r.ButtonComponent("/music-restore", m.restore)
	m.registerQueue(r)
	m.registerPlaylists(r)
}

func (m *Module) Listeners() []bot.EventListener {
	return []bot.EventListener{bot.NewListenerFunc(m.onVoiceState), bot.NewListenerFunc(m.onReady)}
}

// onReady ends every session: a new gateway connection drops the voice connections of the previous one, and
// Discord sends no voice state for that, so the players would stay around in silence.
func (m *Module) onReady(*events.Ready) {
	m.endAll("⏹️ I lost my connection to Discord, so the music stopped. Use `/play` to start again.")
}

// Shutdown ends every session before the bot exits, so no now-playing message with dead buttons stays behind.
func (m *Module) Shutdown(ctx context.Context) {
	done := make(chan struct{})
	wg := m.endAll("⏹️ I'm restarting, so the music stopped. Use `/play` in a minute to start again.")
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (m *Module) endAll(why string) *sync.WaitGroup {
	m.mu.Lock()
	players := slices.Collect(maps.Values(m.players))
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, p := range players {
		wg.Go(func() { m.leave(p, why) })
	}
	return &wg
}

// ---- player management ----

func (m *Module) player(guildID snowflake.ID) *Player {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.players[guildID]
}

func (m *Module) destroy(guildID snowflake.ID) {
	m.mu.Lock()
	p := m.players[guildID]
	delete(m.players, guildID)
	if p != nil {
		m.joining[guildID] = true // a session started now would get the connection that is being closed
	}
	m.mu.Unlock()
	if p != nil {
		p.shutdown()
		m.mu.Lock()
		delete(m.joining, guildID)
		m.mu.Unlock()
	}
}

// join returns the guild's player, connecting to channelID if there is none.
func (m *Module) join(ctx context.Context, guildID, channelID, textChannel snowflake.ID) (*Player, error) {
	m.mu.Lock()
	if p := m.players[guildID]; p != nil {
		m.mu.Unlock()
		if cur := p.Channel(); cur != channelID {
			return nil, app.Errorf("I'm already playing in %s. Join that channel instead.", discord.ChannelMention(cur))
		}
		if textChannel != 0 { // the dashboard has none: keep posting where the bot did
			p.mu.Lock()
			p.textChannel = textChannel
			p.mu.Unlock()
		}
		return p, nil
	}
	if m.joining[guildID] {
		m.mu.Unlock()
		return nil, app.Errorf("I'm still connecting or leaving. Try again in a moment.")
	}
	m.joining[guildID] = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.joining, guildID)
		m.mu.Unlock()
	}()

	if self, ok := m.app.Client.Caches.SelfMember(guildID); ok {
		if ch, ok := m.app.Client.Caches.Channel(channelID); ok {
			perms := m.app.Client.Caches.MemberPermissionsInChannel(ch, self)
			if !perms.Has(discord.PermissionConnect, discord.PermissionSpeak) {
				return nil, app.Errorf("I need **Connect** and **Speak** permissions in %s.", discord.ChannelMention(channelID))
			}
		}
	}

	conn := m.newConn(guildID)
	openCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := conn.Open(openCtx, channelID, false, true); err != nil {
		closeCtx, c2 := context.WithTimeout(context.Background(), 5*time.Second)
		conn.Close(closeCtx)
		c2()
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, app.Errorf("Timed out connecting to voice. Please try again.")
		}
		return nil, fmt.Errorf("open voice connection: %w", err)
	}
	if textChannel == 0 { // started from the dashboard: use the voice channel's own chat
		textChannel = channelID
	}
	p := newPlayer(m, guildID, channelID, textChannel, conn)
	conn.SetOpusFrameProvider(p)
	m.mu.Lock()
	m.players[guildID] = p
	m.mu.Unlock()
	p.SetAlone(m.listeners(guildID, channelID) == 0) // they may have left while the bot was connecting
	return p, nil
}

func (m *Module) onVoiceState(e *events.GuildVoiceStateUpdate) {
	guildID := e.VoiceState.GuildID
	p := m.player(guildID)
	if p == nil {
		return
	}
	if e.VoiceState.UserID == m.app.Client.ID() {
		if e.VoiceState.ChannelID == nil {
			go m.destroy(guildID) // disconnected (kicked from voice or channel deleted); waits for Discord
			return
		}
		p.setChannel(*e.VoiceState.ChannelID) // possibly moved by a moderator
	}
	p.SetAlone(m.listeners(guildID, p.Channel()) == 0)
}

// listeners counts non-bot users in the channel.
func (m *Module) listeners(guildID, channelID snowflake.ID) int {
	n := 0
	for vs := range m.app.Client.Caches.VoiceStates(guildID) {
		if vs.ChannelID == nil || *vs.ChannelID != channelID {
			continue
		}
		if mem, ok := m.app.Client.Caches.Member(guildID, vs.UserID); ok && mem.User.Bot {
			continue
		}
		n++
	}
	return n
}

func (m *Module) userChannel(guildID, userID snowflake.ID) (snowflake.ID, bool) {
	vs, ok := m.app.Client.Caches.VoiceState(guildID, userID)
	if !ok || vs.ChannelID == nil {
		return 0, false
	}
	return *vs.ChannelID, true
}

// ---- commands ----

// fullPlaylistOpt opts in to loading everything when a video link also carries a playlist or mix.
var fullPlaylistOpt = discord.ApplicationCommandOptionBool{
	Name: "full-playlist", Description: "If a video link is part of a playlist or mix, add all of it (default: just the video)",
}

// textChannel is where the music's messages go: the current channel, unless the member may not write there.
func textChannel(e *handler.CommandEvent) snowflake.ID {
	if app.RequireCanPost(e) != nil {
		return 0
	}
	return e.Channel().ID()
}

func (m *Module) play(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	guildID := *e.GuildID()
	channelID, err := m.StartableChannel(e.Ctx, guildID, e.Member())
	if err != nil {
		return err
	}
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	res, err := m.PlayQuery(e.Ctx, PlayRequest{
		GuildID: guildID, VoiceChannel: channelID, TextChannel: textChannel(e), Member: e.Member(), Next: d.Bool("next"),
	}, d.String("query"), d.Bool(fullPlaylistOpt.Name))
	if err != nil {
		return err
	}
	tracks, pos := res.Tracks, res.Position
	var msg string
	switch {
	case res.IsPlaylist:
		msg = fmt.Sprintf("📃 Queued **%s**.", res.Count())
	case pos == 0:
		msg = fmt.Sprintf("▶️ Starting %s", trackLink(tracks[0]))
	default:
		msg = fmt.Sprintf("➕ Queued %s at position **%d**.", trackLink(tracks[0]), pos)
	}
	_, err = e.UpdateInteractionResponse(discord.MessageUpdate{Content: &msg, AllowedMentions: &discord.AllowedMentions{}})
	return err
}

type controlFunc func(p *Player, d discord.SlashCommandInteractionData, e *handler.CommandEvent) error

// control wraps commands that change playback: requires an active player, the user in its channel, and music access.
func (m *Module) control(fn controlFunc) handler.SlashCommandHandler {
	return func(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
		p, err := m.authorize(e.Ctx, *e.GuildID(), e.Member())
		if err != nil {
			return err
		}
		return fn(p, d, e)
	}
}

func (m *Module) authorize(ctx context.Context, guildID snowflake.ID, member *discord.ResolvedMember) (*Player, error) {
	p := m.player(guildID)
	if p == nil {
		return nil, app.Errorf("Nothing is playing.")
	}
	botChannel := p.Channel()
	if ch, ok := m.userChannel(guildID, member.User.ID); !ok || ch != botChannel {
		return nil, app.Errorf("You need to be in %s to control playback.", discord.ChannelMention(botChannel))
	}
	if err := m.checkDJ(ctx, guildID, member); err != nil {
		return nil, err
	}
	return p, nil
}

// checkDJ enforces the server's music access mode. Admins (Manage Server) always pass.
func (m *Module) checkDJ(ctx context.Context, guildID snowflake.ID, member *discord.ResolvedMember) error {
	cfg, err := m.app.Settings.Get(ctx, guildID)
	if err != nil {
		return err
	}
	return musicAccess(cfg, member.Permissions, member.RoleIDs)
}

func musicAccess(cfg guildcfg.Settings, perms discord.Permissions, roles []snowflake.ID) error {
	if cfg.MusicOpen || cfg.DJRole == 0 || perms.Has(discord.PermissionManageGuild) {
		return nil
	}
	if slices.Contains(roles, cfg.DJRole) {
		return nil
	}
	return app.Errorf("You need the %s role to use music.", discord.RoleMention(cfg.DJRole))
}

// by labels an action for the now-playing message.
func by(e interface{ User() discord.User }) string { return " by " + e.User().EffectiveName() }

// done confirms a control action to the invoker only; everyone else sees it on the now-playing message.
func done(e *handler.CommandEvent, format string, args ...any) error {
	return e.CreateMessage(discord.MessageCreate{
		Content: fmt.Sprintf(format, args...), Flags: discord.MessageFlagEphemeral, AllowedMentions: &discord.AllowedMentions{},
	})
}

func (m *Module) skip(p *Player, _ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	prev := p.Skip()
	if prev == nil {
		return app.Errorf("Nothing to skip.")
	}
	p.Note("⏭ Skipped " + prev.Title + by(e))
	return done(e, "⏭ Skipped %s", trackLink(prev))
}

func (m *Module) pause(paused bool) controlFunc {
	return func(p *Player, _ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
		if !p.SetPaused(paused) {
			if paused {
				return app.Errorf("Already paused (or nothing is playing).")
			}
			return app.Errorf("Not paused.")
		}
		if paused {
			p.Note("⏸ Paused" + by(e))
			return done(e, "⏸ Paused.")
		}
		p.Note("▶️ Resumed" + by(e))
		return done(e, "▶️ Resumed.")
	}
}

func (m *Module) stop(p *Player, _ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	m.Stop(p.guildID, e.User().EffectiveName())
	return done(e, "⏹ Stopped and left the channel.")
}

func (m *Module) seek(p *Player, d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	pos, err := parsePosition(d.String("position"))
	if err != nil {
		return app.Errorf("%v", err)
	}
	if err := p.Seek(pos); err != nil {
		return err
	}
	p.Note("⏩ Seeked to " + formatClock(pos) + by(e))
	return done(e, "⏩ Seeking to %s", formatClock(pos))
}

func (m *Module) loop(p *Player, d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	mode := map[string]LoopMode{"off": LoopOff, "track": LoopTrack, "queue": LoopQueue}[d.String("mode")]
	p.SetLoop(mode)
	p.Note("🔁 Loop " + mode.String() + by(e))
	return done(e, "🔁 Loop: **%s**", mode)
}

func (m *Module) shuffle(p *Player, _ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	n := p.Shuffle()
	p.Note("🔀 Shuffled" + by(e))
	return done(e, "🔀 Shuffled %d tracks.", n)
}

func (m *Module) volume(p *Player, d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	v := d.Int("percent")
	p.SetVolume(v)
	p.Note(fmt.Sprintf("🔊 Volume %d%%%s", v, by(e)))
	return done(e, "🔊 Volume set to **%d%%**.", v)
}

func (m *Module) showQueue(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	p := m.player(*e.GuildID())
	if p == nil {
		return app.Errorf("Nothing is playing.")
	}
	embed, buttons := queueMessage(p.Snapshot(), d.Int("page"))
	return e.CreateMessage(discord.MessageCreate{Embeds: []discord.Embed{embed}, Components: buttons,
		AllowedMentions: &discord.AllowedMentions{}, Flags: discord.MessageFlagEphemeral})
}

func (m *Module) queuePage(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	p := m.player(*e.GuildID())
	if p == nil {
		return app.Errorf("Nothing is playing.")
	}
	page, _ := strconv.Atoi(e.Vars["page"])
	embed, buttons := queueMessage(p.Snapshot(), page)
	return e.UpdateMessage(discord.MessageUpdate{Embeds: &[]discord.Embed{embed}, Components: &buttons})
}

func queueMessage(s Snapshot, page int) (discord.Embed, []discord.LayoutComponent) {
	pages := max(1, (len(s.Queue)+queuePageSize-1)/queuePageSize)
	page = min(max(page, 1), pages)
	var b strings.Builder
	if s.Current != nil {
		fmt.Fprintf(&b, "**Now playing:** %s `%s`\n\n", trackLink(s.Current), progress(s))
	}
	if len(s.Queue) == 0 {
		b.WriteString("*The queue is empty.*")
	}
	total := totalDuration(s.Queue)
	start := (page - 1) * queuePageSize
	for i := start; i < min(start+queuePageSize, len(s.Queue)); i++ {
		t := s.Queue[i]
		fmt.Fprintf(&b, "`%d.` %s `%s` · %s\n", i+1, trackLink(t), formatLength(t), discord.UserMention(t.Requester))
	}
	return discord.Embed{
		Title: "Queue", Description: b.String(), Color: app.ColorInfo,
		Footer: &discord.EmbedFooter{Text: fmt.Sprintf("Page %d/%d · %d track%s · %s · loop: %s · volume: %d%%",
			page, pages, len(s.Queue), app.Plural(len(s.Queue)), formatClock(total), s.Loop, s.Volume)},
	}, app.Pager("/queue-page", page, pages)
}

func (m *Module) nowPlaying(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	p := m.player(*e.GuildID())
	if p == nil {
		return app.Errorf("Nothing is playing.")
	}
	s := p.Snapshot()
	if s.Current == nil {
		return app.Errorf("Nothing is playing.")
	}
	return e.CreateMessage(discord.MessageCreate{
		Embeds:          []discord.Embed{nowPlayingEmbed(s)},
		Components:      controls(s),
		AllowedMentions: &discord.AllowedMentions{},
		Flags:           discord.MessageFlagEphemeral,
	})
}

// button handles the now-playing controls. Feedback goes on the now-playing message itself
// ("⏸ Paused by X") rather than new chat lines.
func (m *Module) button(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	p, err := m.authorize(e.Ctx, *e.GuildID(), e.Member())
	if err != nil {
		return err
	}
	switch e.Vars["action"] {
	case "pause":
		if p.SetPaused(true) {
			p.Note("⏸ Paused" + by(e))
		} else if p.SetPaused(false) {
			p.Note("▶️ Resumed" + by(e))
		}
	case "skip":
		if prev := p.Skip(); prev != nil {
			p.Note("⏭ Skipped " + prev.Title + by(e))
		}
		return e.DeferUpdateMessage() // the next track posts a fresh now-playing message
	case "loop":
		p.Note("🔁 Loop " + p.CycleLoop().String() + by(e))
	case "shuffle":
		p.Shuffle()
		p.Note("🔀 Shuffled" + by(e))
	case "stop":
		err := e.DeferUpdateMessage() // first, as leaving the channel can take a while
		m.Stop(p.guildID, e.User().EffectiveName())
		return err
	}
	// Also refresh the message the button was on (it may be a /nowplaying copy).
	s := p.Snapshot()
	return e.UpdateMessage(discord.MessageUpdate{Embeds: &[]discord.Embed{nowPlayingEmbed(s)}, Components: app.Ptr(controls(s))})
}

// ---- formatting ----

func nowPlayingEmbed(s Snapshot) discord.Embed {
	t := s.Current
	if t == nil {
		return discord.Embed{Description: "Nothing is playing.", Color: app.ColorInfo}
	}
	status := "▶️ Now playing"
	if s.Paused {
		status = "⏸ Paused"
	}
	next := "*nothing*"
	if len(s.Queue) > 0 {
		next = trackLink(s.Queue[0])
	}
	return discord.Embed{
		Author:      &discord.EmbedAuthor{Name: status},
		Thumbnail:   thumbnail(t),
		Description: fmt.Sprintf("%s\n`%s`", trackLink(t), progress(s)),
		Color:       app.ColorInfo,
		Fields: []discord.EmbedField{
			{Name: "Requested by", Value: discord.UserMention(t.Requester), Inline: app.Ptr(true)},
			{Name: "Source", Value: string(t.Source), Inline: app.Ptr(true)},
			{Name: "Up next", Value: next, Inline: app.Ptr(true)},
		},
		Footer: &discord.EmbedFooter{Text: footer(s)},
	}
}

func footer(s Snapshot) string {
	text := fmt.Sprintf("Loop: %s · Volume: %d%% · %d in queue", s.Loop, s.Volume, len(s.Queue))
	if s.LastAction != "" {
		text = s.LastAction + "\n" + text
	}
	return text
}

func progress(s Snapshot) string {
	if s.Current == nil {
		return ""
	}
	if s.Loading {
		return "loading…"
	}
	if s.Current.Duration <= 0 {
		return formatClock(s.Position) + " / " + formatLength(s.Current)
	}
	const width = 16
	filled := min(width, int(float64(width)*s.Position.Seconds()/s.Current.Duration.Seconds()))
	return formatClock(s.Position) + " " + strings.Repeat("▬", filled) + "🔘" + strings.Repeat("▬", width-filled) + " " + formatClock(s.Current.Duration)
}

func trackLink(t *Track) string {
	title := app.Truncate(strings.NewReplacer("[", "(", "]", ")").Replace(t.Title), 80)
	if t.URL == "" {
		return "**" + title + "**"
	}
	return fmt.Sprintf("[%s](<%s>)", title, t.URL)
}

// thumbnail is the video's picture, for YouTube tracks.
func thumbnail(t *Track) *discord.EmbedResource {
	u, err := url.Parse(t.URL)
	if err != nil {
		return nil
	}
	id := u.Query().Get("v")
	if u.Hostname() == "youtu.be" {
		id = strings.Trim(u.Path, "/")
	}
	if id == "" || Classify(t.URL).Source != SourceYouTube {
		return nil
	}
	return &discord.EmbedResource{URL: "https://i.ytimg.com/vi/" + url.PathEscape(id) + "/mqdefault.jpg"}
}

// formatLength is how long a track is, as far as that's known.
func formatLength(t *Track) string {
	switch {
	case t.Live:
		return "live"
	case t.Duration <= 0:
		return "?:??"
	}
	return formatClock(t.Duration)
}

func formatClock(d time.Duration) string {
	total := int(d.Round(time.Second).Seconds())
	h, m, s := total/3600, total/60%60, total%60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%d:%02d", m, s)
}

// parsePosition parses "90", "1:30" or "1:02:03".
func parsePosition(s string) (time.Duration, error) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) == 0 || len(parts) > 3 || parts[0] == "" {
		return 0, fmt.Errorf("invalid position %q: use e.g. 1:30 or 90", s)
	}
	total := 0
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || (i > 0 && n >= 60) {
			return 0, fmt.Errorf("invalid position %q: use e.g. 1:30 or 90", s)
		}
		total = total*60 + n
	}
	return time.Duration(total) * time.Second, nil
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
