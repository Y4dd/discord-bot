package music

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"

	"github.com/Y4dd/jester/internal/app"
)

// Queue positions are 1-based, matching what /queue show lists.

func noTrackAt(pos int) error { return app.Errorf("There's no track at position %d.", pos) }

// Move puts the track at position from at position to. A target past the end means last.
func (p *Player) Move(from, to int) (*Track, int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.moveLocked(from, to)
}

func (p *Player) moveLocked(from, to int) (*Track, int, error) {
	if from < 1 || from > len(p.queue) {
		return nil, 0, noTrackAt(from)
	}
	to = min(max(to, 1), len(p.queue))
	t := p.queue[from-1]
	p.queue = slices.Insert(slices.Delete(p.queue, from-1, from), to-1, t)
	return t, to, nil
}

// RemoveRange removes the tracks from position from to position to (inclusive).
func (p *Player) RemoveRange(from, to int) ([]*Track, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.removeLocked(from, to)
}

func (p *Player) removeLocked(from, to int) ([]*Track, error) {
	if from < 1 || from > len(p.queue) {
		return nil, noTrackAt(from)
	}
	if to < from {
		return nil, app.Errorf("The end of the range must not be before its start.")
	}
	to = min(to, len(p.queue))
	removed := slices.Clone(p.queue[from-1 : to])
	p.queue = slices.Delete(p.queue, from-1, to)
	return removed, nil
}

// Clear empties the queue without touching the current track.
func (p *Player) Clear() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.queue)
	p.queue = nil
	return n
}

// Dedupe removes queued tracks that are already playing or appear earlier in the queue.
func (p *Player) Dedupe() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := map[string]bool{}
	if p.current != nil {
		seen[p.current.Playable] = true
	}
	before := len(p.queue)
	p.queue = slices.DeleteFunc(p.queue, func(t *Track) bool {
		dup := seen[t.Playable]
		seen[t.Playable] = true
		return dup
	})
	return before - len(p.queue)
}

// Jump plays the track at position pos now. The tracks before it are dropped,
// or moved to the end when the whole queue is looping.
func (p *Player) Jump(pos int) (*Track, error) {
	p.mu.Lock()
	return p.jumpUnlock(pos)
}

// jumpUnlock does the work of Jump. It must be called with p.mu held, and releases it.
func (p *Player) jumpUnlock(pos int) (*Track, error) {
	if p.destroyed || pos < 1 || pos > len(p.queue) {
		p.mu.Unlock()
		return nil, noTrackAt(pos)
	}
	t := p.queue[pos-1]
	rest := slices.Clone(p.queue[pos:])
	if p.loop == LoopQueue {
		if p.current != nil {
			rest = append(rest, p.current)
		}
		rest = append(rest, p.queue[:pos-1]...)
	}
	old := p.stream
	p.stream, p.current, p.queue = nil, t, rest
	p.paused, p.frames, p.offset = false, 0, 0
	p.gen++ // discard a track that is still starting
	p.mu.Unlock()
	if old != nil {
		old.Close()
	}
	go p.play(t, 0)
	return t, nil
}

// ---- by track ID ----
//
// The dashboard addresses tracks by ID: positions shift whenever a track ends, so acting on the
// position a browser last saw could hit the wrong one.

func (p *Player) positionOf(id uint64) (int, error) {
	i := slices.IndexFunc(p.queue, func(t *Track) bool { return t.ID == id })
	if i < 0 {
		return 0, app.Errorf("That track is no longer in the queue.")
	}
	return i + 1, nil
}

func (p *Player) MoveID(id uint64, to int) (*Track, int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	from, err := p.positionOf(id)
	if err != nil {
		return nil, 0, err
	}
	return p.moveLocked(from, to)
}

func (p *Player) RemoveID(id uint64) (*Track, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pos, err := p.positionOf(id)
	if err != nil {
		return nil, err
	}
	removed, err := p.removeLocked(pos, pos)
	if err != nil {
		return nil, err
	}
	return removed[0], nil
}

func (p *Player) JumpID(id uint64) (*Track, error) {
	p.mu.Lock()
	pos, err := p.positionOf(id)
	if err != nil {
		p.mu.Unlock()
		return nil, err
	}
	return p.jumpUnlock(pos)
}

// ---- commands ----

func positionOpt(name, desc string, required bool) discord.ApplicationCommandOption {
	return discord.ApplicationCommandOptionInt{Name: name, Description: desc, Required: required, MinValue: app.Ptr(1), Autocomplete: true}
}

func queueCommand() discord.SlashCommandCreate {
	sub := func(name, desc string, opts ...discord.ApplicationCommandOption) discord.ApplicationCommandOption {
		return discord.ApplicationCommandOptionSubCommand{Name: name, Description: desc, Options: opts}
	}
	return guildCmd("queue", "See and change what plays next",
		sub("show", "Show the queue",
			discord.ApplicationCommandOptionInt{Name: "page", Description: "Page number", MinValue: app.Ptr(1)}),
		sub("move", "Move a track to another place in the queue",
			positionOpt("position", "Track to move (type a number or part of the title)", true),
			positionOpt("to", "New position (1 = plays next)", true)),
		sub("jump", "Jump straight to a track in the queue",
			positionOpt("position", "Track to play now (type a number or part of the title)", true)),
		sub("remove", "Remove one or more tracks from the queue",
			positionOpt("position", "Track to remove (type a number or part of the title)", true),
			positionOpt("to", "Remove everything from position up to this one", false)),
		sub("clear", "Empty the queue but keep the current track playing"),
		sub("dedupe", "Remove duplicate tracks from the queue"),
	)
}

func (m *Module) registerQueue(r handler.Router) {
	r.Route("/queue", func(r handler.Router) {
		r.SlashCommand("/show", m.showQueue)
		r.SlashCommand("/move", m.control(m.move))
		r.SlashCommand("/jump", m.control(m.jump))
		r.SlashCommand("/remove", m.control(m.remove))
		r.SlashCommand("/clear", m.control(m.clearQueue))
		r.SlashCommand("/dedupe", m.control(m.dedupe))
		for _, c := range []string{"/move", "/jump", "/remove"} {
			r.Autocomplete(c, m.queueAutocomplete)
		}
	})
	r.ButtonComponent("/queue-page/{page}", m.queuePage)
}

func (m *Module) move(p *Player, d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	t, pos, err := p.Move(d.Int("position"), d.Int("to"))
	if err != nil {
		return err
	}
	p.Note(fmt.Sprintf("↕️ Moved %s to #%d%s", t.Title, pos, by(e)))
	return done(e, "↕️ Moved %s to position **%d**.", trackLink(t), pos)
}

func (m *Module) jump(p *Player, d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	t, err := p.Jump(d.Int("position"))
	if err != nil {
		return err
	}
	p.Note("⏭ Jumped to " + t.Title + by(e))
	return done(e, "⏭ Jumping to %s", trackLink(t))
}

func (m *Module) remove(p *Player, d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	from := d.Int("position")
	to, ok := d.OptInt("to")
	if !ok {
		to = from
	}
	removed, err := p.RemoveRange(from, to)
	if err != nil {
		return err
	}
	if len(removed) == 1 {
		p.Note("🗑 Removed " + removed[0].Title + by(e))
		return done(e, "🗑 Removed %s", trackLink(removed[0]))
	}
	p.Note(fmt.Sprintf("🗑 Removed %d tracks%s", len(removed), by(e)))
	return done(e, "🗑 Removed **%d tracks**.", len(removed))
}

func (m *Module) clearQueue(p *Player, _ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	n := p.Clear()
	if n == 0 {
		return app.Errorf("The queue is already empty.")
	}
	p.Note(fmt.Sprintf("🧹 Cleared %d track%s%s", n, app.Plural(n), by(e)))
	return done(e, "🧹 Cleared **%d track%s** from the queue.", n, app.Plural(n))
}

func (m *Module) dedupe(p *Player, _ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	n := p.Dedupe()
	if n == 0 {
		return done(e, "No duplicates in the queue.")
	}
	p.Note(fmt.Sprintf("🧹 Removed %d duplicate%s%s", n, app.Plural(n), by(e)))
	return done(e, "🧹 Removed **%d duplicate%s**.", n, app.Plural(n))
}

func (m *Module) queueAutocomplete(e *handler.AutocompleteEvent) error {
	p := m.player(*e.GuildID())
	if p == nil {
		return e.AutocompleteResult(nil)
	}
	// While typing, Discord sends integer options as raw text, which may be part of a title.
	var typed any = ""
	_ = json.Unmarshal(e.Data.Focused().Value, &typed)
	return e.AutocompleteResult(queueChoices(p.Snapshot().Queue, fmt.Sprint(typed)))
}

// queueChoices suggests queue positions whose number starts with, or title contains, the typed text.
func queueChoices(queue []*Track, typed string) []discord.AutocompleteChoice {
	typed = strings.ToLower(strings.TrimSpace(typed))
	var choices []discord.AutocompleteChoice
	for i, t := range queue {
		if len(choices) == 25 {
			break
		}
		num := strconv.Itoa(i + 1)
		if !strings.HasPrefix(num, typed) && !strings.Contains(strings.ToLower(t.Title), typed) {
			continue
		}
		choices = append(choices, discord.AutocompleteChoiceInt{Name: app.Truncate(num+". "+t.Title, 100), Value: i + 1})
	}
	return choices
}

func totalDuration(tracks []*Track) time.Duration {
	var total time.Duration
	for _, t := range tracks {
		total += t.Duration
	}
	return total
}
