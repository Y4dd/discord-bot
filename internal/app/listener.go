package app

import (
	"log/slog"

	"github.com/disgoorg/disgo/bot"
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
