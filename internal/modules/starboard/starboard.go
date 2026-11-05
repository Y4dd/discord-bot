// Package starboard reposts messages that collect enough star reactions.
package starboard

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"

	"github.com/amjadw/discord-bot/internal/app"
	"github.com/amjadw/discord-bot/internal/guildcfg"
)

type Module struct {
	app *app.App
	mu  sync.Mutex // serializes updates so concurrent reactions don't create duplicate posts
}

func New(a *app.App) *Module { return &Module{app: a} }

func (m *Module) Name() string                                 { return "starboard" }
func (m *Module) Commands() []discord.ApplicationCommandCreate { return nil }
func (m *Module) Register(handler.Router)                      {}

func (m *Module) Listeners() []bot.EventListener {
	return []bot.EventListener{
		bot.NewListenerFunc(func(e *events.GuildMessageReactionAdd) {
			m.handle(e.GuildID, e.ChannelID, e.MessageID, e.Emoji)
		}),
		bot.NewListenerFunc(func(e *events.GuildMessageReactionRemove) {
			m.handle(e.GuildID, e.ChannelID, e.MessageID, e.Emoji)
		}),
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
	return id == 0 && name == want.Name
}

func (m *Module) handle(guildID, channelID, messageID snowflake.ID, emoji discord.PartialEmoji) {
	ctx := context.Background()
	cfg, err := m.app.Settings.Get(ctx, guildID)
	if err != nil || cfg.StarboardChannel == 0 || channelID == cfg.StarboardChannel {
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
	if !matches(cfg, eid, ename) {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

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

	var starMsg int64
	err = m.app.DB.QueryRowContext(ctx, `SELECT starboard_message_id FROM starboard_posts WHERE source_message_id = ?`, int64(messageID)).Scan(&starMsg)
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		m.app.Logger.Warn("starboard lookup", slog.Any("err", err))
		return
	}

	content := fmt.Sprintf("%s **%d** · %s", cfg.StarEmoji(), stars, discord.ChannelMention(channelID))
	switch {
	case exists:
		// Keep the post once it made it, just update the count.
		if _, err := m.app.Client.Rest.UpdateMessage(cfg.StarboardChannel, snowflake.ID(starMsg), discord.MessageUpdate{Content: &content}); err != nil {
			if app.IsNotFound(err) {
				_, _ = m.app.DB.ExecContext(ctx, `DELETE FROM starboard_posts WHERE source_message_id = ?`, int64(messageID))
			}
			return
		}
		_, _ = m.app.DB.ExecContext(ctx, `UPDATE starboard_posts SET stars = ? WHERE source_message_id = ?`, stars, int64(messageID))
	case stars >= cfg.StarThreshold():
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
		_, _ = m.app.DB.ExecContext(ctx,
			`INSERT INTO starboard_posts (guild_id, source_channel_id, source_message_id, starboard_message_id, stars) VALUES (?, ?, ?, ?, ?)`,
			int64(guildID), int64(channelID), int64(messageID), int64(post.ID), stars)
	}
}

func starEmbed(msg *discord.Message) discord.Embed {
	e := discord.Embed{
		Author:      &discord.EmbedAuthor{Name: msg.Author.EffectiveName(), IconURL: msg.Author.EffectiveAvatarURL()},
		Description: msg.Content,
		Color:       0xFFAC33,
		Timestamp:   &msg.CreatedAt,
	}
	for _, a := range msg.Attachments {
		if a.ContentType != nil && strings.HasPrefix(*a.ContentType, "image/") {
			e.Image = &discord.EmbedResource{URL: a.URL}
			break
		}
	}
	if e.Description == "" && e.Image == nil && len(msg.Embeds) > 0 {
		e.Description = msg.Embeds[0].Description
	}
	return e
}
