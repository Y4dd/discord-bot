package events

import (
	"context"
	"log/slog"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
)

// Listeners follow changes made to the events in Discord itself.
func (m *Module) Listeners() []bot.EventListener {
	return []bot.EventListener{
		app.AsyncListener(m.app.Logger, func(e *events.GuildScheduledEventUpdate) { m.onChange(e.GuildScheduled) }),
		app.AsyncListener(m.app.Logger, func(e *events.GuildScheduledEventDelete) { m.onChange(e.GuildScheduled) }),
	}
}

func (m *Module) onChange(ev discord.GuildScheduledEvent) {
	// The bot's own changes end up here too. They hold the lock until they are stored, so nothing is left to follow.
	defer m.mu.Lock(ev.GuildID)()
	ctx := context.Background()
	s, err := m.store.ByDiscordEvent(ctx, ev.GuildID, ev.ID)
	if err == nil && s != nil {
		err = m.follow(ctx, s)
	}
	if err != nil {
		m.app.Logger.Warn("follow a change to an event", slog.Any("err", err), slog.String("event", ev.ID.String()))
	}
}

// follow makes s match its Discord event. It asks for the current state, because updates can arrive out of order.
func (m *Module) follow(ctx context.Context, s *Series) error {
	ev, err := m.app.Client.Rest.GetGuildScheduledEvent(s.GuildID, s.DiscordEventID, false)
	if app.IsNotFound(err) || err == nil && (ev.Status == discord.ScheduledEventStatusCompleted || ev.Status == discord.ScheduledEventStatusCancelled) {
		// Someone ended or deleted this occurrence. A repeating event goes on with the next one.
		return m.advance(ctx, s, maxTime(time.Now(), s.NextStart))
	}
	if app.IsForbidden(err) {
		return nil // can't look, so go by what is stored
	}
	if err != nil {
		return err
	}
	old, oldEnd := s.NextStart, s.NextEnd()
	s.Name, s.Description = ev.Name, ev.Description
	s.ChannelID, s.Location = snowflake.ID(0), ""
	if ev.ChannelID != nil {
		s.ChannelID = *ev.ChannelID
	} else if ev.EntityMetaData != nil {
		s.Location = ev.EntityMetaData.Location
	}
	if s.NextStart = ev.ScheduledStartTime.Truncate(time.Second); !s.NextStart.Equal(old) && s.RRule != "" {
		// Only this occurrence moved. Continue the rule from the one after it, or moving an event
		// to an earlier day would make its original day the next occurrence.
		// shortcut: a rule with COUNT starts counting again here, store the original slot if that matters.
		next, more, err := NextOccurrence(s.RRule, s.DTStartLocal(), old)
		if err != nil {
			return err
		}
		if more {
			s.DTStart = next
		} else {
			s.RRule = ""
		}
	}
	if ev.ScheduledEndTime != nil {
		s.Duration = ev.ScheduledEndTime.Truncate(time.Second).Sub(s.NextStart)
	}
	return m.save(ctx, s, old, !s.NextStart.Equal(old) || !s.NextEnd().Equal(oldEnd))
}
