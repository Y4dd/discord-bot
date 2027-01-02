package music

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
)

// leave ends a session nobody asked to end, and posts why with a button that brings its queue back.
func (m *Module) leave(p *Player, why string) {
	s := p.Snapshot()
	m.destroy(p.guildID)
	var tracks []*Track
	if s.Current != nil {
		tracks = append(tracks, s.Current)
	}
	tracks = append(tracks, s.Queue...)
	tracks = tracks[:min(len(tracks), maxQueue)]
	if len(tracks) == 0 {
		p.say("%s", why)
		return
	}
	if err := m.saveQueue(context.Background(), `INSERT OR REPLACE`, p.guildID, tracks); err != nil {
		m.app.Logger.Warn("save queue", slog.Any("err", err), slog.String("guild", p.guildID.String()))
		p.say("%s", why)
		return
	}
	p.post(why, discord.NewActionRow(discord.NewPrimaryButton(fmt.Sprintf("Bring back the queue (%d)", len(tracks)), "/music-restore")))
}

func (m *Module) saveQueue(ctx context.Context, insert string, guildID snowflake.ID, tracks []*Track) error {
	data, err := json.Marshal(tracks)
	if err == nil {
		_, err = m.app.DB.ExecContext(ctx, insert+` INTO saved_queues (guild_id, tracks) VALUES (?, ?)`, int64(guildID), string(data))
	}
	return err
}

// restore answers the button: it queues the saved songs again, the interrupted one from its start.
func (m *Module) restore(_ discord.ButtonInteractionData, e *handler.ComponentEvent) error {
	guildID := *e.GuildID()
	channelID, err := m.StartableChannel(e.Ctx, guildID, e.Member())
	if err != nil {
		return err
	}
	if err := e.DeferUpdateMessage(); err != nil {
		return err
	}
	var data string
	// Taken out first, so two clicks can't queue everything twice.
	err = m.app.DB.QueryRowContext(e.Ctx, `DELETE FROM saved_queues WHERE guild_id = ? RETURNING tracks`, int64(guildID)).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return app.Errorf("That queue was already brought back.")
	}
	if err != nil {
		return err
	}
	var saved []*Track
	if err := json.Unmarshal([]byte(data), &saved); err != nil {
		return fmt.Errorf("read saved queue: %w", err)
	}
	tracks := make([]Track, len(saved))
	for i, t := range saved {
		tracks[i] = *t
	}
	if _, err := m.enqueue(e.Ctx, PlayRequest{GuildID: guildID, VoiceChannel: channelID, TextChannel: e.Channel().ID(), Member: e.Member()}, tracks); err != nil {
		// Keep it for another try, unless a newer one was saved meanwhile.
		if err := m.saveQueue(e.Ctx, `INSERT OR IGNORE`, guildID, saved); err != nil {
			m.app.Logger.Warn("save queue", slog.Any("err", err), slog.String("guild", guildID.String()))
		}
		return err
	}
	_, err = e.UpdateInteractionResponse(discord.MessageUpdate{
		Content:    app.Ptr(fmt.Sprintf("🎶 %s brought back the queue.", e.User().Mention())),
		Components: &[]discord.LayoutComponent{}, AllowedMentions: &discord.AllowedMentions{},
	})
	return err
}
