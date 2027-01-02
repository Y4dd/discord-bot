package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"
	_ "time/tzdata" // embed timezone data so event timezones work in minimal containers

	"github.com/disgoorg/disgo"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/config"
	"github.com/Y4dd/jester/internal/dave"
	"github.com/Y4dd/jester/internal/db"
	"github.com/Y4dd/jester/internal/guildcfg"
	"github.com/Y4dd/jester/internal/modules"
	"github.com/Y4dd/jester/internal/modules/music"
	"github.com/Y4dd/jester/internal/scheduler"
	"github.com/Y4dd/jester/internal/usercfg"
	"github.com/Y4dd/jester/internal/web"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	conn, err := db.Open(ctx, cfg.DBPath)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer conn.Close()

	a := &app.App{
		DB:        conn,
		Scheduler: scheduler.New(conn, logger),
		Settings:  guildcfg.NewStore(conn),
		Users:     usercfg.NewStore(conn),
		Config:    cfg,
		Logger:    logger,
	}
	mods := modules.All(a)

	router := app.NewRouter(ctx, logger)

	var commands, dmCommands []discord.ApplicationCommandCreate
	for _, m := range mods {
		for _, c := range m.Commands() {
			if sc, ok := c.(discord.SlashCommandCreate); ok && cfg.DevGuildID != 0 && slices.Equal(sc.Contexts, app.DMOnly) {
				dmCommands = append(dmCommands, c)
				continue
			}
			commands = append(commands, c)
		}
		m.Register(router)
		if jm, ok := m.(app.JobModule); ok {
			for typ, h := range jm.Jobs() {
				a.Scheduler.Handle(typ, h)
			}
		}
	}

	if !dave.Enabled {
		logger.Warn("built with -tags nodave: voice connections will not work")
	}

	var client *bot.Client
	err = app.WaitForDiscord(ctx, logger, func() (err error) { // asks Discord for the gateway's address
		client, err = disgo.New(cfg.DiscordToken,
			bot.WithLogger(logger),
			bot.WithGatewayConfigOpts(gateway.WithIntents(
				gateway.IntentGuilds,
				gateway.IntentGuildMembers, // privileged: enable "Server Members Intent" in the developer portal
				gateway.IntentGuildModeration,
				gateway.IntentGuildMessages,
				gateway.IntentMessageContent, // privileged: needed for starboard text and ticket transcripts
				gateway.IntentGuildMessageReactions,
				gateway.IntentGuildVoiceStates,
				gateway.IntentGuildScheduledEvents,
			)),
			bot.WithCacheConfigOpts(cache.WithCaches(
				cache.FlagGuilds, cache.FlagChannels, cache.FlagRoles, cache.FlagMembers, cache.FlagVoiceStates,
			)),
			bot.WithVoiceManagerConfigOpts(dave.VoiceOpts()...),
			bot.WithEventListeners(router),
			bot.WithEventListenerFunc(func(e *events.Ready) {
				logger.Info("connected", slog.String("user", e.User.Username), slog.Int("guilds", len(e.Guilds)))
			}),
		)
		return err
	})
	if err != nil {
		return fmt.Errorf("create client: %w", err)
	}
	a.Client = client
	for _, m := range mods {
		if lm, ok := m.(app.ListenerModule); ok {
			client.AddEventListeners(lm.Listeners()...)
		}
	}

	var guildIDs []snowflake.ID
	if cfg.DevGuildID != 0 {
		guildIDs = []snowflake.ID{cfg.DevGuildID}
	}
	if err := app.WaitForDiscord(ctx, logger, func() error { return handler.SyncCommands(client, commands, guildIDs) }); err != nil {
		return fmt.Errorf("sync commands: %w", err)
	}
	// Commands registered to one guild never show up in DMs. Add these one by one, because a
	// global sync would delete every other global command.
	for _, c := range dmCommands {
		if err := app.WaitForDiscord(ctx, logger, func() error {
			_, err := client.Rest.CreateGlobalCommand(client.ApplicationID, c)
			return err
		}); err != nil {
			return fmt.Errorf("register /%s: %w", c.CommandName(), err)
		}
	}
	logger.Info("synced commands", slog.Int("count", len(commands)+len(dmCommands)), slog.Bool("dev_guild", cfg.DevGuildID != 0))

	if err := client.OpenGateway(ctx); err != nil {
		return fmt.Errorf("open gateway: %w", err)
	}
	for _, m := range mods {
		if sm, ok := m.(app.StarterModule); ok {
			if err := sm.Start(); err != nil {
				return fmt.Errorf("start %s: %w", m.Name(), err)
			}
		}
	}
	jobsDone := make(chan struct{})
	go func() { a.Scheduler.Run(ctx); close(jobsDone) }()
	go db.RunBackups(ctx, conn, cfg.DBPath, logger)

	if cfg.WebEnabled() {
		startWeb(ctx, a, mods)
	} else {
		logger.Info("dashboard is off: set DISCORD_CLIENT_SECRET to enable it")
	}

	logger.Info("bot is running, press Ctrl-C to stop")
	<-ctx.Done()
	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	finishCtx, cancelFinish := context.WithTimeout(shutdownCtx, 5*time.Second) // leaves time to sign off from Discord
	defer cancelFinish()
	for _, m := range mods {
		if mm, ok := m.(*music.Module); ok {
			mm.Shutdown(finishCtx)
		}
	}
	select {
	case <-jobsDone:
	case <-finishCtx.Done():
		logger.Warn("stopping before all scheduled jobs are done; they run again at the next start")
	}
	client.Close(shutdownCtx)
	return nil
}

// startWeb serves the dashboard in the background. If it fails, the bot itself keeps running.
func startWeb(ctx context.Context, a *app.App, mods []app.Module) {
	for _, m := range mods {
		if mm, ok := m.(*music.Module); ok {
			go func() {
				if err := web.New(a, mm).Run(ctx); err != nil {
					a.Logger.Error("dashboard stopped", slog.Any("err", err))
				}
			}()
		}
	}
}
