package onboarding

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
)

const memberPage = 1000 // the most Discord lists at once

// handledUntil remembers that nobody who joined up to t has to be looked at again.
func (m *Module) handledUntil(guildID snowflake.ID, t time.Time) {
	if _, err := m.app.DB.Exec(`INSERT INTO joins_handled VALUES (?, ?) ON CONFLICT DO UPDATE SET until = MAX(until, excluded.until)`,
		int64(guildID), t.Unix()); err != nil {
		m.app.Logger.Warn("remember handled joins", slog.Any("err", err), slog.String("guild", guildID.String()))
	}
}

// admitMissed gives who joined while the bot was offline their roles. They aren't welcomed: after a long outage
// that would ping many people at once. Everyone else is left alone, as a moderator may have taken a role away.
func (m *Module) admitMissed(e *events.GuildReady) {
	now := time.Now()
	if err := m.findMissed(context.Background(), e); err != nil {
		m.app.Logger.Warn("look for members who joined while offline", slog.Any("err", err), slog.String("guild", e.GuildID.String()))
		return // the next start looks again
	}
	m.handledUntil(e.GuildID, now)
}

func (m *Module) findMissed(ctx context.Context, e *events.GuildReady) error {
	var until int64
	err := m.app.DB.QueryRowContext(ctx, `SELECT until FROM joins_handled WHERE guild_id = ?`, int64(e.GuildID)).Scan(&until)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // new here: who is already in the server is left alone
	}
	if err != nil {
		return err
	}
	cfg, err := m.app.Settings.Get(ctx, e.GuildID)
	if err != nil || len(cfg.AutoRoles) == 0 && len(cfg.LevelRewards) == 0 {
		return err
	}
	client := e.Client()
	// shortcut: reads the whole member list, 1 request per 1000 members. Ask for the newest only if servers get huge.
	for after := snowflake.ID(0); ; {
		members, err := client.Rest.GetMembers(e.GuildID, memberPage, after)
		if err != nil {
			return err
		}
		for _, mem := range members {
			after = mem.User.ID
			if mem.JoinedAt == nil || mem.JoinedAt.Unix() <= until {
				continue
			}
			client.Caches.AddMember(mem) // so that accepting the rules later is noticed
			waiting := discord.Member{Pending: true}
			client.EventManager.DispatchEvent(&events.GuildMemberUpdate{OldMember: waiting, // what app.OnAdmitted looks for
				GenericGuildMember: &events.GenericGuildMember{GenericEvent: e.GenericEvent, GuildID: e.GuildID, Member: mem}})
		}
		if len(members) < memberPage {
			return nil
		}
	}
}
