// Package modules lists every feature module in registration order.
package modules

import (
	"github.com/amjadw/discord-bot/internal/app"
	"github.com/amjadw/discord-bot/internal/modules/birthdays"
	"github.com/amjadw/discord-bot/internal/modules/core"
	"github.com/amjadw/discord-bot/internal/modules/events"
	"github.com/amjadw/discord-bot/internal/modules/giveaways"
	"github.com/amjadw/discord-bot/internal/modules/leveling"
	"github.com/amjadw/discord-bot/internal/modules/moderation"
	"github.com/amjadw/discord-bot/internal/modules/music"
	"github.com/amjadw/discord-bot/internal/modules/onboarding"
	"github.com/amjadw/discord-bot/internal/modules/polls"
	"github.com/amjadw/discord-bot/internal/modules/reminders"
	"github.com/amjadw/discord-bot/internal/modules/roles"
	"github.com/amjadw/discord-bot/internal/modules/starboard"
	"github.com/amjadw/discord-bot/internal/modules/tags"
	"github.com/amjadw/discord-bot/internal/modules/tickets"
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
		tags.New(a),
		tickets.New(a),
		birthdays.New(a),
	}
}
