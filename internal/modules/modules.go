// Package modules lists every feature module in registration order.
package modules

import (
	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/modules/ai"
	"github.com/Y4dd/jester/internal/modules/birthdays"
	"github.com/Y4dd/jester/internal/modules/core"
	"github.com/Y4dd/jester/internal/modules/events"
	"github.com/Y4dd/jester/internal/modules/giveaways"
	"github.com/Y4dd/jester/internal/modules/leveling"
	"github.com/Y4dd/jester/internal/modules/moderation"
	"github.com/Y4dd/jester/internal/modules/music"
	"github.com/Y4dd/jester/internal/modules/onboarding"
	"github.com/Y4dd/jester/internal/modules/polls"
	"github.com/Y4dd/jester/internal/modules/reminders"
	"github.com/Y4dd/jester/internal/modules/requests"
	"github.com/Y4dd/jester/internal/modules/roles"
	"github.com/Y4dd/jester/internal/modules/starboard"
	"github.com/Y4dd/jester/internal/modules/tickets"
)

func All(a *app.App) []app.Module {
	c := core.New(a)
	c.Modules = []app.Module{
		c,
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
	return c.Modules
}
