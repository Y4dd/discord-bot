// Package modules lists every feature module in registration order.
package modules

import (
	"github.com/Y4dd/discord-bot/internal/app"
	"github.com/Y4dd/discord-bot/internal/modules/ai"
	"github.com/Y4dd/discord-bot/internal/modules/birthdays"
	"github.com/Y4dd/discord-bot/internal/modules/core"
	"github.com/Y4dd/discord-bot/internal/modules/events"
	"github.com/Y4dd/discord-bot/internal/modules/giveaways"
	"github.com/Y4dd/discord-bot/internal/modules/leveling"
	"github.com/Y4dd/discord-bot/internal/modules/moderation"
	"github.com/Y4dd/discord-bot/internal/modules/music"
	"github.com/Y4dd/discord-bot/internal/modules/onboarding"
	"github.com/Y4dd/discord-bot/internal/modules/polls"
	"github.com/Y4dd/discord-bot/internal/modules/reminders"
	"github.com/Y4dd/discord-bot/internal/modules/requests"
	"github.com/Y4dd/discord-bot/internal/modules/roles"
	"github.com/Y4dd/discord-bot/internal/modules/starboard"
	"github.com/Y4dd/discord-bot/internal/modules/tickets"
)

func All(a *app.App) []app.Module {
	return []app.Module{
		core.New(a),
		moderation.New(a),
		events.New(a),
		music.New(a),
		onboarding.New(a),
		roles.New(a),
		leveling.New(a),
		starboard.New(a),
		giveaways.New(a),
		polls.New(a),
		reminders.New(a),
		tickets.New(a),
		birthdays.New(a),
		requests.New(a),
		ai.New(a),
	}
}
