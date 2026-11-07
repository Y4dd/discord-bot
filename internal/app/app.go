// Package app holds shared dependencies and the module contract every feature implements.
package app

import (
	"database/sql"
	"log/slog"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"

	"github.com/Y4dd/discord-bot/internal/config"
	"github.com/Y4dd/discord-bot/internal/guildcfg"
	"github.com/Y4dd/discord-bot/internal/scheduler"
	"github.com/Y4dd/discord-bot/internal/usercfg"
)

// App is the dependency container handed to every module.
// Client is set after the disgo client is built, before the gateway opens,
// so handlers and jobs may use it but module constructors must not.
type App struct {
	Client    *bot.Client
	DB        *sql.DB
	Scheduler *scheduler.Scheduler
	Settings  *guildcfg.Store
	Users     *usercfg.Store
	Config    config.Config
	Logger    *slog.Logger
}

// Module is a self-contained feature.
type Module interface {
	Name() string
	// Commands returns the application commands this module owns.
	Commands() []discord.ApplicationCommandCreate
	// Register attaches interaction handlers (commands, components, modals, autocomplete).
	Register(r handler.Router)
}

// ListenerModule is implemented by modules that react to gateway events.
type ListenerModule interface {
	Listeners() []bot.EventListener
}

// JobModule is implemented by modules that run scheduled jobs.
type JobModule interface {
	Jobs() map[string]scheduler.HandlerFunc
}

// StarterModule is implemented by modules that need a hook once the gateway is ready.
type StarterModule interface {
	Start() error
}
