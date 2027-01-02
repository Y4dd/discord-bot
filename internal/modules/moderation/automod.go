package moderation

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
)

// Automod removes spam and invites to other servers, for servers that turn it on. Who did it gets a warning, which
// counts towards the automatic timeout and ban like any other.

const (
	floodCount   = 8 // messages in floodWindow. Discord itself stops people at 10 in one channel.
	floodWindow  = 10 * time.Second
	repeatCount  = 4 // times the same text in repeatWindow, in any channel
	repeatWindow = 30 * time.Second
	massMentions = 10          // people and roles in one message
	warnEvery    = time.Minute // one burst is one warning
	// warningLasts keeps a few slips over the years from adding up to a ban that no moderator decided on.
	warningLasts = 30 * 24 * time.Hour
	maxLookups   = 3 // different invites looked up per message; nobody needs more for their own server
)

// shortcut: finds plain links only, not ones disguised with spaces or a link shortener. Extend it if people do that.
var inviteLink = regexp.MustCompile(`(?i)\b(?:discord(?:app)?\.com/invite|discord\.gg)/([\w-]{2,100})`)

type said struct {
	channel, id snowflake.ID
	text        string
	removed     bool
}

type chatter struct {
	recent []said
	warned time.Time
	seen   time.Time
}

// watch remembers the last moments of everyone who is talking.
type watch struct {
	mu       sync.Mutex
	chatters map[[2]snowflake.ID]*chatter // by server and user
	swept    time.Time
}

// chatter must be called with the lock held.
func (w *watch) chatter(guildID, userID snowflake.ID, now time.Time) *chatter {
	if now.Sub(w.swept) > warnEvery {
		for k, c := range w.chatters {
			if now.Sub(c.seen) > warnEvery {
				delete(w.chatters, k)
			}
		}
		w.swept = now
	}
	key := [2]snowflake.ID{guildID, userID}
	c := w.chatters[key]
	if c == nil {
		if w.chatters == nil {
			w.chatters = map[[2]snowflake.ID]*chatter{}
		}
		c = &chatter{}
		w.chatters[key] = c
	}
	c.seen = now
	return c
}

// spam adds a message and, if it makes its author a spammer, says why and which messages to remove.
func (w *watch) spam(guildID, userID snowflake.ID, msg said, mentions int) (why string, remove []said) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := msg.id.Time() // not time.Now: after a dropped connection, Discord sends what was missed all at once
	c := w.chatter(guildID, userID, now)
	keep := c.recent[:0]
	for _, s := range c.recent {
		if now.Sub(s.id.Time()) < repeatWindow {
			keep = append(keep, s)
		}
	}
	c.recent = append(keep, msg)

	flood := func(s said) bool { return now.Sub(s.id.Time()) < floodWindow }
	same := func(s said) bool { return s.text != "" && s.text == msg.text }
	count := func(match func(said) bool) (n int) {
		for _, s := range c.recent {
			if match(s) {
				n++
			}
		}
		return n
	}
	var match func(said) bool
	switch {
	case mentions >= massMentions:
		why, match = fmt.Sprintf("mentioned %d people at once", mentions), func(s said) bool { return s.id == msg.id }
	case count(same) >= repeatCount:
		why, match = "sent the same message over and over", same
	case count(flood) >= floodCount:
		why, match = "sent too many messages at once", flood
	default:
		return "", nil
	}
	for i, s := range c.recent {
		if match(s) && !s.removed {
			c.recent[i].removed = true
			remove = append(remove, s)
		}
	}
	return why, remove
}

// mayWarn reports whether this is the first offence in a while.
func (w *watch) mayWarn(guildID, userID snowflake.ID) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	c := w.chatter(guildID, userID, now)
	if now.Sub(c.warned) < warnEvery {
		return false
	}
	c.warned = now
	return true
}

// onEdited looks for invites that were added later.
func (m *Module) onEdited(e *events.GuildMessageUpdate) {
	// Pins and link previews arrive as updates too. Those of old messages are left alone.
	if at := e.Message.EditedTimestamp; at != nil && time.Since(*at) < time.Minute {
		m.automod(e.GenericGuildMessage, true)
	}
}

func (m *Module) automod(e *events.GenericGuildMessage, edited bool) {
	msg := e.Message
	if msg.Author.Bot || msg.Author.System || msg.WebhookID != nil || msg.Member == nil {
		return
	}
	ctx := context.Background()
	cfg, err := m.app.Settings.Get(ctx, e.GuildID)
	if err != nil || !cfg.AutomodSpam && !cfg.AutomodInvites {
		return
	}
	author := *msg.Member
	author.GuildID, author.User = e.GuildID, msg.Author // Discord leaves these out here
	where, exempt := m.channelOf(e.ChannelID, author)
	if exempt {
		return
	}

	text := msg.Content
	for _, s := range msg.MessageSnapshots { // forwarded messages
		text += "\n" + s.Message.Content
	}
	this := said{channel: e.ChannelID, id: e.MessageID, text: strings.ToLower(strings.TrimSpace(text))}
	var why string
	var remove []said
	if cfg.AutomodSpam && !edited {
		why, remove = m.watch.spam(e.GuildID, msg.Author.ID, this, len(msg.Mentions)+len(msg.MentionRoles))
	}
	if why == "" && cfg.AutomodInvites {
		if code := m.foreignInvite(e.GuildID, text); code != "" {
			why, remove = "posted an invite to another server (discord.gg/"+code+")", []said{this}
		}
	}
	if why == "" || !m.remove(e.GuildID, why, remove) || !m.watch.mayWarn(e.GuildID, msg.Author.ID) {
		return
	}

	c := &Case{GuildID: e.GuildID, Action: ActionWarn, TargetID: msg.Author.ID, ModeratorID: m.app.Client.ID(), Reason: "Automatic: " + why + where,
		ExpiresAt: time.Now().Add(warningLasts)}
	count, err := m.giveWarning(ctx, c)
	if err != nil {
		m.app.Logger.Error("automod warning", slog.Any("err", err), slog.String("guild", e.GuildID.String()))
		return
	}
	var perms *discord.Permissions
	if self, ok := m.app.Client.Caches.SelfMember(e.GuildID); ok {
		perms = app.Ptr(m.app.Client.Caches.MemberPermissions(self))
	}
	if _, err := m.escalate(ctx, e.GuildID, perms, author, count); err != nil {
		m.modLog(ctx, e.GuildID, discord.Embed{Title: "Automatic punishment failed", Color: app.ColorWarn,
			Description: msg.Author.Mention() + " has " + fmt.Sprint(count) + " warnings. " + err.Error()})
	}
}

// channelOf names the channel for the case, and reports whether member moderates it.
func (m *Module) channelOf(id snowflake.ID, member discord.Member) (where string, moderator bool) {
	caches := m.app.Client.Caches
	perms := caches.MemberPermissions(member)
	if ch, ok := caches.Channel(id); ok {
		where = " in #" + ch.Name()
		if t, ok := ch.(discord.GuildThread); ok { // has the permissions of its channel
			ch, ok = caches.Channel(*t.ParentID())
			if !ok {
				return where, perms.Has(discord.PermissionManageMessages)
			}
		}
		perms = caches.MemberPermissionsInChannel(ch, member)
	}
	return where, perms.Has(discord.PermissionManageMessages)
}

// foreignInvite returns the first invite in text that doesn't lead to this server, or "".
func (m *Module) foreignInvite(guildID snowflake.ID, text string) string {
	known := map[string]bool{}
	for _, match := range inviteLink.FindAllStringSubmatch(text, -1) {
		code := match[1]
		if known[code] {
			continue
		}
		if len(known) == maxLookups {
			return code
		}
		known[code] = true
		inv, err := m.app.Client.Rest.GetInvite(code)
		if err != nil && !app.IsNotFound(err) {
			m.app.Logger.Warn("look up invite", slog.Any("err", err), slog.String("guild", guildID.String()))
			continue // better to miss one than to warn someone for an invite to this server
		}
		if err != nil || inv.Guild == nil || inv.Guild.ID != guildID {
			return code
		}
	}
	return ""
}

// remove deletes messages and reports whether that worked for any of them.
func (m *Module) remove(guildID snowflake.ID, why string, msgs []said) (removed bool) {
	channels := map[snowflake.ID][]snowflake.ID{}
	for _, s := range msgs {
		channels[s.channel] = append(channels[s.channel], s.id)
	}
	for channel, ids := range channels {
		if err := m.deleteMessages(channel, ids, rest.WithReason("Automatic: "+why)); err != nil && !app.IsNotFound(err) {
			m.app.Logger.Warn("automod couldn't remove messages", slog.Any("err", err), slog.String("guild", guildID.String()), slog.String("channel", channel.String()))
			continue
		}
		removed = true
	}
	return removed
}
