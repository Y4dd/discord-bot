package app

import (
	"log/slog"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/events"
)

// AsyncListener runs f in its own goroutine. disgo calls listeners one by one on the goroutine that
// reads the gateway, so a listener that waits for Discord's API would hold up every command.
func AsyncListener[E bot.Event](logger *slog.Logger, f func(E)) bot.EventListener {
	return bot.NewListenerFunc(func(e E) {
		go func() {
			defer func() {
				if r := recover(); r != nil {
					logPanic(logger, "panic in event listener", r)
				}
			}()
			f(e)
		}()
	})
}

// OnAdmitted calls f for new members once they may take part: when they join or, in servers that have people
// accept rules first, when they have. Roles given before that could open channels to people who never accepted.
// Who joined while the bot was offline follows when it is back (onboarding's admitMissed).
// shortcut: who joined before the bot went offline and accepted meanwhile is missed, store who is waiting if that happens.
func OnAdmitted(logger *slog.Logger, f func(*events.GenericGuildMember)) []bot.EventListener {
	return []bot.EventListener{
		AsyncListener(logger, func(e *events.GuildMemberJoin) {
			if !e.Member.Pending {
				f(e.GenericGuildMember)
			}
		}),
		AsyncListener(logger, func(e *events.GuildMemberUpdate) {
			if e.OldMember.Pending && !e.Member.Pending {
				f(e.GenericGuildMember)
			}
		}),
	}
}
