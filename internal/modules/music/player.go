package music

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
)

type LoopMode int

const (
	LoopOff LoopMode = iota
	LoopTrack
	LoopQueue
)

func (l LoopMode) String() string {
	return [...]string{"off", "track", "queue"}[l]
}

const (
	idleTimeout  = 3 * time.Minute // nothing playing
	aloneTimeout = 2 * time.Minute // nobody else in the channel
	frameLength  = 20 * time.Millisecond
	maxQueue     = 500
	maxFails     = 5 // songs in a row that may fail before the rest of the queue isn't tried
)

// nextTrackID numbers queue entries, so the same song queued twice can be told apart.
var nextTrackID atomic.Uint64

// Player is a guild's music session. It implements voice.OpusFrameProvider: the voice
// connection pulls a frame every 20ms, and the player hands out frames from the current stream.
type Player struct {
	m         *Module
	guildID   snowflake.ID
	channelID snowflake.ID
	conn      voice.Conn
	ctx       context.Context
	cancel    context.CancelFunc

	mu          sync.Mutex
	textChannel snowflake.ID
	queue       []*Track
	current     *Track
	stream      *audioStream
	loading     bool
	gen         int // bumped whenever the playing stream is replaced, to discard stale async starts
	paused      bool
	loop        LoopMode
	volume      int
	frames      int64
	offset      time.Duration
	npMessage   snowflake.ID
	npChannel   snowflake.ID // textChannel can change while the message is up
	npEditing   bool         // an edit of the message is running
	npStale     bool         // the message is out of date
	lastAction  string       // shown on the now-playing message instead of posting a chat line
	idleTimer   *time.Timer
	aloneTimer  *time.Timer
	destroyed   bool
	fails       int // songs in a row that failed
	ready       *readySong
}

// readySong is the next song, loaded before the current one ends: that takes about 8 seconds on YouTube.
type readySong struct {
	track  *Track
	volume int
	at     time.Time
	stream *audioStream // nil while it is starting, or if that failed
}

var _ voice.OpusFrameProvider = (*Player)(nil)

func newPlayer(m *Module, guildID, channelID, textChannel snowflake.ID, conn voice.Conn) *Player {
	ctx, cancel := context.WithCancel(context.Background())
	return &Player{m: m, guildID: guildID, channelID: channelID, textChannel: textChannel, conn: conn,
		ctx: ctx, cancel: cancel, volume: 100}
}

// ProvideOpusFrame is called by the audio sender every 20ms. It must never block for long.
func (p *Player) ProvideOpusFrame() ([]byte, error) {
	p.mu.Lock()
	s := p.stream
	if s == nil || p.paused {
		p.mu.Unlock()
		return nil, nil
	}
	select {
	case frame, ok := <-s.frames:
		if ok { // counted before unlocking, or a volume change could play it again
			p.frames++
			p.loadNextLocked()
		}
		p.mu.Unlock()
		if !ok {
			p.onStreamEnd(s)
		}
		return frame, nil
	default:
		p.mu.Unlock()
		return nil, nil // still buffering
	}
}

func (p *Player) Close() {}

func (p *Player) Channel() snowflake.ID {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.channelID
}

func (p *Player) setChannel(id snowflake.ID) {
	p.mu.Lock()
	p.channelID = id
	p.mu.Unlock()
}

func (p *Player) onStreamEnd(s *audioStream) {
	p.mu.Lock()
	if p.stream != s {
		p.mu.Unlock()
		return
	}
	p.stream = nil
	prev := p.current
	played, pos := time.Duration(p.frames)*frameLength, p.positionLocked()
	p.mu.Unlock()
	outcome := finished
	switch {
	case s.err == nil || prev == nil:
	case played > 0 && prev.Duration > 0 && pos >= prev.Duration-5*time.Second: // nothing left worth resuming
	case played >= minResume && !prev.Live:
		p.m.app.Logger.Warn("stream broke off, resuming", slog.Any("err", s.err), slog.String("track", prev.Title), slog.Duration("at", pos))
		go p.play(prev, pos)
		return
	default:
		outcome = failed
		p.m.app.Logger.Warn("stream ended with error", slog.Any("err", s.err), slog.String("track", prev.Title))
		p.say("⚠️ Playback of **%s** failed: %s", prev.Title, plainReason(s.err.Error()))
	}
	go p.advance(prev, outcome)
}

// minResume is how much must have played before a broken stream is resumed, so one that keeps breaking isn't retried forever.
const minResume = 10 * time.Second

// outcome is why a track stopped playing.
type outcome int

const (
	finished outcome = iota
	skipped
	failed
)

// advance picks the track after prev according to the loop mode and starts it.
func (p *Player) advance(prev *Track, why outcome) {
	p.mu.Lock()
	// Something else may have moved on from prev already (two quick skips, or a skip as the track ends).
	if p.destroyed || p.current != prev {
		p.mu.Unlock()
		return
	}
	if why == failed {
		p.fails++
	} else {
		p.fails = 0
	}
	var next *Track
	left := len(p.queue)
	gaveUp := p.fails >= maxFails && left > 0 // YouTube refuses everything, say: don't post a warning for each song
	switch {
	case gaveUp:
		p.fails = 0
	case p.loop == LoopTrack && prev != nil && why == finished:
		next = prev
	default:
		if p.loop == LoopQueue && prev != nil && why != failed { // a broken track would fail forever
			p.queue = append(p.queue, prev)
		}
		if len(p.queue) > 0 {
			next, p.queue = p.queue[0], p.queue[1:]
		}
	}
	p.current = next
	p.paused, p.frames, p.offset = false, 0, 0 // a volume change while next is starting would begin it where prev was
	if next == nil {
		p.loading = false // a skip may have discarded a track that was still starting
		p.dropReadyLocked()
	}
	p.mu.Unlock()

	if next == nil {
		p.clearNowPlaying()
		p.startIdleTimer()
		if gaveUp {
			p.say("⚠️ %d songs in a row failed, so I stopped. Songs still in the queue: %d. Add one to try again.", maxFails, left)
		}
		return
	}
	p.play(next, 0)
}

// play starts streaming t from position seek, replacing whatever is playing.
func (p *Player) play(t *Track, seek time.Duration) {
	p.mu.Lock()
	if p.destroyed || p.current != t { // a seek or volume change that lost to a skip
		p.mu.Unlock()
		return
	}
	p.gen++
	gen := p.gen
	old := p.stream
	p.stream = nil
	p.loading = true
	volume := p.volume
	var s *audioStream
	if r := p.ready; r != nil && r.track == t && r.volume == volume && seek == 0 && time.Since(r.at) < maxReadyAge {
		s, r.stream = r.stream, nil
	}
	p.dropReadyLocked()
	p.stopTimer(&p.idleTimer)
	p.mu.Unlock()
	if old != nil {
		old.Close()
	}

	// Download/decoding failures surface asynchronously through onStreamEnd.
	var err error
	if s == nil {
		s, err = p.m.openStream(p.ctx, t.Playable, seek, volume)
	}
	if err != nil {
		p.mu.Lock()
		stale := gen != p.gen || p.destroyed
		if !stale {
			p.loading = false
		}
		p.mu.Unlock()
		if !stale {
			p.say("⚠️ Couldn't play **%s**: %v. Skipping.", t.Title, err)
			go p.advance(t, failed)
		}
		return
	}

	p.mu.Lock()
	if gen != p.gen || p.destroyed {
		p.mu.Unlock()
		s.Close()
		return
	}
	p.stream, p.frames, p.offset, p.loading = s, 0, seek, false
	p.mu.Unlock()
	if seek == 0 {
		p.postNowPlaying(t)
	} else {
		p.refreshNowPlaying()
	}
}

const (
	loadAhead = 20 * time.Second
	// maxReadyAge is when a loaded song is loaded again instead: its download stalls until it plays, and sites hang up on that.
	maxReadyAge = time.Minute
)

// upNextLocked is the track that plays when the current one ends, or nil.
func (p *Player) upNextLocked() *Track {
	switch {
	case p.loop == LoopTrack || p.loop == LoopQueue && len(p.queue) == 0:
		return p.current
	case len(p.queue) > 0:
		return p.queue[0]
	}
	return nil
}

// loadNextLocked starts loading the next song when the current one is about to end, or another one if the queue has changed since.
func (p *Player) loadNextLocked() {
	if p.current == nil || p.current.Live || p.current.Duration == 0 || p.current.Duration-p.positionLocked() > loadAhead {
		return
	}
	t := p.upNextLocked()
	if t != nil && t.Live {
		t = nil // it would start with what was said a while ago
	}
	if p.ready == nil && t == nil || p.ready != nil && p.ready.track == t {
		return
	}
	p.dropReadyLocked()
	if t == nil {
		return
	}
	r := &readySong{track: t, volume: p.volume, at: time.Now()}
	p.ready = r
	go func() {
		s, err := p.m.openStream(p.ctx, t.Playable, 0, r.volume)
		if err != nil {
			return // play tries again, and reports it
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.ready != r {
			s.Close()
			return
		}
		r.stream = s
	}()
}

func (p *Player) dropReadyLocked() {
	if p.ready != nil && p.ready.stream != nil {
		p.ready.stream.Close()
	}
	p.ready = nil
}

// Enqueue adds as many of tracks as fit and starts playback if idle.
// Returns how many were added and the 1-based queue position of the first one.
func (p *Player) Enqueue(tracks []*Track, playNext bool) (added, pos int, err error) {
	p.mu.Lock()
	room := maxQueue - len(p.queue)
	if room <= 0 {
		p.mu.Unlock()
		return 0, 0, app.Errorf("The queue is full (%d tracks).", maxQueue)
	}
	tracks = tracks[:min(room, len(tracks))]
	for _, t := range tracks {
		t.ID = nextTrackID.Add(1)
	}
	pos = len(p.queue) + 1
	if playNext {
		p.queue = append(append([]*Track{}, tracks...), p.queue...)
		pos = 1
	} else {
		p.queue = append(p.queue, tracks...)
	}
	idle := p.current == nil && !p.loading
	p.mu.Unlock()
	if idle {
		go p.advance(nil, finished)
		if pos == 1 { // otherwise songs left from before come first
			return len(tracks), 0, nil
		}
	}
	return len(tracks), pos, nil
}

func (p *Player) Skip() *Track {
	p.mu.Lock()
	prev := p.current
	old := p.stream
	p.stream = nil
	p.gen++
	p.mu.Unlock()
	if old != nil {
		old.Close()
	}
	go p.advance(prev, skipped)
	return prev
}

func (p *Player) SetPaused(paused bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.current == nil || p.paused == paused {
		return false
	}
	p.paused = paused
	return true
}

func (p *Player) Seek(pos time.Duration) error {
	p.mu.Lock()
	t := p.current
	p.mu.Unlock()
	if t == nil {
		return app.Errorf("Nothing is playing.")
	}
	if t.Live {
		return app.Errorf("You can't seek in a live stream.")
	}
	if t.Duration > 0 && pos >= t.Duration {
		return app.Errorf("That's past the end of the track (%s).", formatClock(t.Duration))
	}
	go p.play(t, pos)
	return nil
}

func (p *Player) SetVolume(v int) {
	p.mu.Lock()
	p.volume = v
	t, old := p.current, p.stream
	pos := p.positionLocked()
	p.mu.Unlock()
	switch {
	case t == nil:
	case t.Live:
		go p.play(t, 0) // seeking means discarding audio up to pos, which would take that long again
	case old == nil:
		go p.play(t, pos)
	default:
		go p.changeVolume(t, old, pos, v)
	}
}

const (
	swapAt      = 25 // frames that must be ready before changing streams, half a second
	swapTimeout = 30 * time.Second
)

// changeVolume starts t again with volume v, because ffmpeg applies it, and lets the old stream play until the new one
// has caught up with it: loading takes seconds.
func (p *Player) changeVolume(t *Track, old *audioStream, from time.Duration, v int) {
	s, err := p.m.openStream(p.ctx, t.Playable, from, v)
	if err != nil {
		go p.play(t, from) // tries again, and reports it
		return
	}
	p.mu.Lock()
	p.dropReadyLocked() // the next song has the old volume
	p.mu.Unlock()
	tick := time.NewTicker(frameLength)
	defer tick.Stop()
	for deadline := time.Now().Add(swapTimeout); ; <-tick.C {
		p.mu.Lock()
		if p.destroyed || p.stream != old || p.volume != v { // the song ended, was skipped or sought, or the volume changed again
			p.mu.Unlock()
			s.Close()
			return
		}
		pos := p.positionLocked()
		for from < pos && len(s.frames) > 0 { // what the old stream has played meanwhile
			if _, ok := <-s.frames; !ok {
				break
			}
			from += frameLength
		}
		if from >= pos && len(s.frames) >= swapAt {
			p.stream, p.frames, p.offset = s, 0, from
			p.mu.Unlock()
			old.Close()
			return
		}
		p.mu.Unlock()
		if time.Now().After(deadline) {
			s.Close()
			go p.play(t, pos)
			return
		}
	}
}

func (p *Player) SetLoop(l LoopMode) {
	p.mu.Lock()
	p.loop = l
	p.mu.Unlock()
}

func (p *Player) CycleLoop() LoopMode {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loop = (p.loop + 1) % 3
	return p.loop
}

func (p *Player) Shuffle() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	rand.Shuffle(len(p.queue), func(i, j int) { p.queue[i], p.queue[j] = p.queue[j], p.queue[i] })
	return len(p.queue)
}

type Snapshot struct {
	Current  *Track
	Queue    []*Track
	Position time.Duration
	Paused   bool
	Loop     LoopMode
	Volume   int
	Loading  bool
	// LastAction is the most recent control action, e.g. "⏸ Paused by Amjad".
	LastAction string
}

func (p *Player) Snapshot() Snapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Snapshot{Current: p.current, Queue: append([]*Track(nil), p.queue...), Position: p.positionLocked(),
		Paused: p.paused, Loop: p.loop, Volume: p.volume, Loading: p.loading, LastAction: p.lastAction}
}

// Note records an action (shown on the now-playing message) and refreshes that message,
// so controls give feedback without posting new lines in the channel.
func (p *Player) Note(action string) {
	p.mu.Lock()
	p.lastAction = action
	p.mu.Unlock()
	p.refreshNowPlaying()
}

// refreshNowPlaying updates the message in the background: Discord delays edits that come quickly after each other,
// and nobody's click should wait for that. Changes made during an edit are shown together by one more.
func (p *Player) refreshNowPlaying() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.npStale = true
	if p.npEditing {
		return
	}
	p.npEditing = true
	go func() {
		for {
			p.mu.Lock()
			id, ch := p.npMessage, p.npChannel
			if !p.npStale || id == 0 {
				p.npEditing = false
				p.mu.Unlock()
				return
			}
			p.npStale = false
			p.mu.Unlock()
			s := p.Snapshot()
			_, _ = p.m.app.Client.Rest.UpdateMessage(ch, id, discord.MessageUpdate{
				Embeds: &[]discord.Embed{nowPlayingEmbed(s)}, Components: app.Ptr(controls(s)),
			})
		}
	}()
}

func (p *Player) positionLocked() time.Duration {
	return p.offset + time.Duration(p.frames)*frameLength
}

// ---- lifecycle ----

func (p *Player) startIdleTimer() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.destroyed {
		return
	}
	p.stopTimer(&p.idleTimer)
	p.idleTimer = time.AfterFunc(idleTimeout, func() {
		p.mu.Lock()
		idle := p.current == nil && !p.loading
		p.mu.Unlock()
		if idle {
			p.m.leave(p, fmt.Sprintf("👋 Left the voice channel after %s of inactivity.", app.FormatDuration(idleTimeout)))
		}
	})
}

// SetAlone starts or cancels the "everyone left" timer.
func (p *Player) SetAlone(alone bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.destroyed { // its timer would end the server's next session
		return
	}
	if !alone {
		p.stopTimer(&p.aloneTimer)
		return
	}
	if p.aloneTimer != nil {
		return
	}
	p.aloneTimer = time.AfterFunc(aloneTimeout, func() {
		p.m.leave(p, "👋 Left because everyone else left the voice channel.")
	})
}

func (p *Player) stopTimer(t **time.Timer) {
	if *t != nil {
		(*t).Stop()
		*t = nil
	}
}

// shutdown stops playback and releases resources. Called by Module.destroy.
func (p *Player) shutdown() {
	p.mu.Lock()
	if p.destroyed {
		p.mu.Unlock()
		return
	}
	p.destroyed = true
	p.gen++
	old := p.stream
	p.stream, p.current, p.queue = nil, nil, nil
	p.dropReadyLocked()
	p.stopTimer(&p.idleTimer)
	p.stopTimer(&p.aloneTimer)
	p.mu.Unlock()
	p.cancel()
	if old != nil {
		old.Close()
	}
	p.clearNowPlaying()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p.conn.Close(ctx)
}

// ---- messages ----

func (p *Player) say(format string, args ...any) { p.post(fmt.Sprintf(format, args...)) }

func (p *Player) post(text string, components ...discord.LayoutComponent) {
	p.mu.Lock()
	ch := p.textChannel
	p.mu.Unlock()
	if ch == 0 {
		return
	}
	_, _ = p.m.app.Client.Rest.CreateMessage(ch, discord.MessageCreate{
		Content: text, Components: components, AllowedMentions: &discord.AllowedMentions{},
	})
}

func (p *Player) postNowPlaying(t *Track) {
	p.clearNowPlaying()
	p.mu.Lock()
	ch := p.textChannel
	p.mu.Unlock()
	if ch == 0 {
		return
	}
	s := p.Snapshot()
	msg, err := p.m.app.Client.Rest.CreateMessage(ch, discord.MessageCreate{
		Embeds:          []discord.Embed{nowPlayingEmbed(s)},
		Components:      controls(s),
		AllowedMentions: &discord.AllowedMentions{},
	})
	if err != nil {
		return
	}
	p.mu.Lock()
	stale := p.destroyed || p.current != t || p.npMessage != 0 // skipped, stopped or posted again meanwhile
	if !stale {
		p.npMessage, p.npChannel = msg.ID, ch
	}
	p.mu.Unlock()
	if stale {
		_ = p.m.app.Client.Rest.DeleteMessage(ch, msg.ID)
	}
}

func (p *Player) clearNowPlaying() {
	p.mu.Lock()
	id, ch := p.npMessage, p.npChannel
	p.npMessage = 0
	p.mu.Unlock()
	if id != 0 {
		_ = p.m.app.Client.Rest.DeleteMessage(ch, id)
	}
}

func controls(s Snapshot) []discord.LayoutComponent {
	pause := "⏸ Pause"
	if s.Paused {
		pause = "▶️ Resume"
	}
	return []discord.LayoutComponent{
		discord.NewActionRow(
			discord.NewSecondaryButton(pause, "/music/pause"),
			discord.NewPrimaryButton("⏭ Skip", "/music/skip"),
			discord.NewSecondaryButton("🔁 Loop", "/music/loop"),
			discord.NewSecondaryButton("🔀 Shuffle", "/music/shuffle"),
			discord.NewDangerButton("⏹ Stop", "/music/stop"),
		),
		discord.NewActionRow(discord.NewSecondaryButton("❤️ Like", "/music-like")),
	}
}
