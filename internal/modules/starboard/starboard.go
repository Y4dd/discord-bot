// Package starboard reposts messages that collect enough star reactions.
package starboard

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/guildcfg"
)

type Module struct {
	app *app.App
	mu  app.GuildLocks // serializes updates so concurrent reactions don't create duplicate posts
}

func New(a *app.App) *Module { return &Module{app: a} }

func (m *Module) Name() string                                 { return "starboard" }
func (m *Module) Commands() []discord.ApplicationCommandCreate { return nil }
func (m *Module) Register(handler.Router)                      {}

func (m *Module) Listeners() []bot.EventListener {
	return []bot.EventListener{
		app.AsyncListener(m.app.Logger, func(e *events.GuildMessageReactionAdd) {
			m.onReaction(e.GuildID, e.ChannelID, e.MessageID, e.Emoji)
		}),
		app.AsyncListener(m.app.Logger, func(e *events.GuildMessageReactionRemove) {
			m.onReaction(e.GuildID, e.ChannelID, e.MessageID, e.Emoji)
		}),
		app.AsyncListener(m.app.Logger, func(e *events.GuildMessageReactionRemoveEmoji) {
			m.onReaction(e.GuildID, e.ChannelID, e.MessageID, e.Emoji)
		}),
		app.AsyncListener(m.app.Logger, func(e *events.GuildMessageReactionRemoveAll) {
			m.update(e.GuildID, e.ChannelID, e.MessageID, false)
		}),
		app.AsyncListener(m.app.Logger, func(e *events.GuildMessageUpdate) {
			m.update(e.GuildID, e.ChannelID, e.MessageID, false)
		}),
		app.AsyncListener(m.app.Logger, func(e *events.GuildMessageDelete) { m.remove(e.GuildID, e.MessageID) }),
	}
}

// matches reports whether a reaction emoji equals the configured star emoji.
func matches(cfg guildcfg.Settings, id snowflake.ID, name string) bool {
	want, ok := app.ParseEmoji(cfg.StarEmoji())
	if !ok {
		return false
	}
	if want.ID != 0 {
		return id == want.ID
	}
	// Some keyboards add an invisible "show this as an emoji" character that Discord leaves out, or the other way round.
	plain := func(s string) string { return strings.ReplaceAll(s, "\ufe0f", "") }
	return id == 0 && plain(name) == plain(want.Name)
}

func (m *Module) onReaction(guildID, channelID, messageID snowflake.ID, emoji discord.PartialEmoji) {
	cfg, err := m.app.Settings.Get(context.Background(), guildID)
	if err != nil {
		return
	}
	var eid snowflake.ID
	var ename string
	if emoji.ID != nil {
		eid = *emoji.ID
	}
	if emoji.Name != nil {
		ename = *emoji.Name
	}
	if matches(cfg, eid, ename) {
		m.update(guildID, channelID, messageID, true)
	}
}

// find returns the starboard's copy of a message, or 0 if it has none.
func (m *Module) find(ctx context.Context, messageID snowflake.ID) (snowflake.ID, error) {
	var id int64
	err := m.app.DB.QueryRowContext(ctx, `SELECT starboard_message_id FROM starboard_posts WHERE source_message_id = ?`, int64(messageID)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return snowflake.ID(id), err
}

// remove takes a message that was deleted off the starboard too: its author or a moderator wanted it gone.
func (m *Module) remove(guildID, messageID snowflake.ID) {
	ctx := context.Background()
	defer m.mu.Lock(guildID)()
	starMsg, err := m.find(ctx, messageID)
	if err == nil && starMsg == 0 {
		return
	}
	cfg, cfgErr := m.app.Settings.Get(ctx, guildID)
	if err = errors.Join(err, cfgErr); err == nil && cfg.StarboardChannel != 0 {
		err = m.app.Client.Rest.DeleteMessage(cfg.StarboardChannel, starMsg)
	}
	if err != nil && !app.IsNotFound(err) {
		m.app.Logger.Warn("remove from the starboard", slog.Any("err", err), slog.String("guild", guildID.String()))
		return
	}
	_, _ = m.app.DB.ExecContext(ctx, `DELETE FROM starboard_posts WHERE source_message_id = ?`, int64(messageID))
}

// update brings the starboard's copy of a message up to date. With add, a message that has enough stars gets one.
func (m *Module) update(guildID, channelID, messageID snowflake.ID, add bool) {
	ctx := context.Background()
	cfg, err := m.app.Settings.Get(ctx, guildID)
	if err != nil || cfg.StarboardChannel == 0 || channelID == cfg.StarboardChannel {
		return
	}

	defer m.mu.Lock(guildID)()

	starMsg, err := m.find(ctx, messageID)
	if err != nil {
		m.app.Logger.Warn("starboard lookup", slog.Any("err", err))
		return
	}
	if starMsg == 0 && !add {
		return
	}
	msg, err := m.app.Client.Rest.GetMessage(channelID, messageID)
	if err != nil {
		return
	}
	stars := 0
	for _, r := range msg.Reactions {
		if matches(cfg, r.Emoji.ID, r.Emoji.Name) {
			stars = r.Count
		}
	}

	content := fmt.Sprintf("%s **%d** · %s", cfg.StarEmoji(), stars, discord.ChannelMention(channelID))
	share := shareable(m.app.Client.Caches, channelID, cfg.StarboardChannel)
	switch {
	case starMsg != 0:
		// Keep the post once it made it, just update it. If it was deleted, a moderator didn't want it there: don't
		// post it again.
		edit := discord.MessageUpdate{Content: &content}
		if share { // the channel may have become private since
			edit.Embeds = &[]discord.Embed{starEmbed(msg)}
		}
		if _, err := m.app.Client.Rest.UpdateMessage(cfg.StarboardChannel, starMsg, edit); err != nil {
			return
		}
		_, _ = m.app.DB.ExecContext(ctx, `UPDATE starboard_posts SET stars = ? WHERE source_message_id = ?`, stars, int64(messageID))
	case stars >= cfg.StarThreshold() && share:
		post, err := m.app.Client.Rest.CreateMessage(cfg.StarboardChannel, discord.MessageCreate{
			Content:         content,
			Embeds:          []discord.Embed{starEmbed(msg)},
			Components:      []discord.LayoutComponent{discord.NewActionRow(discord.NewLinkButton("Jump to message", msg.JumpURL()))},
			AllowedMentions: &discord.AllowedMentions{},
		})
		if err != nil {
			m.app.Logger.Warn("starboard post", slog.Any("err", err), slog.String("guild", guildID.String()))
			return
		}
		if _, err := m.app.DB.ExecContext(ctx,
			`INSERT INTO starboard_posts (guild_id, source_channel_id, source_message_id, starboard_message_id, stars) VALUES (?, ?, ?, ?, ?)`,
			int64(guildID), int64(channelID), int64(messageID), int64(post.ID), stars); err != nil {
			// A post the bot doesn't remember would be posted again with every new star.
			m.app.Logger.Error("save starboard post", slog.Any("err", err), slog.String("guild", guildID.String()))
			_ = m.app.Client.Rest.DeleteMessage(cfg.StarboardChannel, post.ID)
		}
	}
}

// shareable reports whether a message from channelID may be reposted to the starboard: it must not come from
// an age-restricted channel (unless the starboard is one too), nor from one that some role can't see although
// it sees the starboard. Comparing the two works on servers that hide everything from new members as well.
func shareable(caches cache.Caches, channelID, starboardID snowflake.ID) bool {
	source, ok := caches.Channel(channelID)
	board, boardOK := caches.Channel(starboardID)
	if !ok || !boardOK || source.Type() == discord.ChannelTypeGuildPrivateThread {
		return false // better to miss a post than to leak one
	}
	if t, isThread := source.(discord.GuildThread); isThread { // threads inherit both from their channel
		if source, ok = caches.Channel(*t.ParentID()); !ok {
			return false
		}
	}
	if ageRestricted(source) && !ageRestricted(board) {
		return false
	}
	guildID := source.GuildID()
	sees := func(ch discord.GuildChannel, role snowflake.ID) bool {
		m := discord.Member{GuildID: guildID, RoleIDs: []snowflake.ID{role}}
		return caches.MemberPermissionsInChannel(ch, m).Has(discord.PermissionViewChannel)
	}
	// Collected first: the loop holds the cache's lock, and sees takes it again, which can deadlock the bot.
	for _, role := range slices.Collect(caches.Roles(guildID)) { // includes @everyone
		if !role.Managed && sees(board, role.ID) && !sees(source, role.ID) {
			return false
		}
	}
	return true
}

func ageRestricted(ch discord.GuildChannel) bool {
	switch c := ch.(type) {
	case discord.GuildForumChannel:
		return c.NSFW
	case discord.GuildMediaChannel:
		return c.NSFW
	case interface{ NSFW() bool }:
		return c.NSFW()
	}
	return false
}

func starEmbed(msg *discord.Message) discord.Embed {
	e := discord.Embed{
		Author:      &discord.EmbedAuthor{Name: msg.Author.EffectiveName(), IconURL: msg.Author.EffectiveAvatarURL()},
		Description: msg.Content,
		Color:       0xFFAC33,
		Timestamp:   &msg.CreatedAt,
	}
	spoiler := false
	for _, a := range msg.Attachments {
		if strings.HasPrefix(a.Filename, "SPOILER_") || a.Flags.Has(discord.AttachmentFlagIsSpoiler) {
			spoiler = true // an embed can't blur an image
			continue
		}
		if a.ContentType != nil && strings.HasPrefix(*a.ContentType, "image/") {
			e.Image = &discord.EmbedResource{URL: a.URL}
			break
		}
	}
	if e.Description == "" && e.Image == nil && len(msg.Embeds) > 0 {
		e.Description = msg.Embeds[0].Description
	}
	if spoiler {
		e.Footer = &discord.EmbedFooter{Text: "Has a spoiler attachment. Jump to the message to see it."}
	}
	return e
}
