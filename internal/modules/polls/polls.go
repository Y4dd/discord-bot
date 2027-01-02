// Package polls creates native Discord polls.
package polls

import (
	"strings"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"

	"github.com/Y4dd/jester/internal/app"
)

type Module struct{}

func New(*app.App) *Module { return &Module{} }

func (m *Module) Name() string { return "polls" }

func (m *Module) Commands() []discord.ApplicationCommandCreate {
	return []discord.ApplicationCommandCreate{
		discord.SlashCommandCreate{
			Name: "poll", Description: "Create a poll", Contexts: app.GuildOnly,
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionString{Name: "question", Description: "The question", Required: true, MaxLength: app.Ptr(300)},
				discord.ApplicationCommandOptionString{Name: "options", Description: "Answers separated by | (2-10), e.g. Pizza | Tacos | Sushi", Required: true},
				discord.ApplicationCommandOptionInt{Name: "hours", Description: "How long the poll runs (default 24, max 768)", MinValue: app.Ptr(1), MaxValue: app.Ptr(768)},
				discord.ApplicationCommandOptionBool{Name: "multiple", Description: "Allow picking multiple answers"},
			},
		},
	}
}

func (m *Module) Register(r handler.Router) {
	r.SlashCommand("/poll", m.poll)
}

// ParseOptions splits "a | b | c" into trimmed, non-empty answers.
func ParseOptions(s string) []string {
	var out []string
	for _, p := range strings.Split(s, "|") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (m *Module) poll(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if err := app.RequireCanPost(e); err != nil {
		return err
	}
	if !e.Member().Permissions.Has(discord.PermissionSendPolls) {
		return app.Errorf("You need the **Create Polls** permission in this channel.")
	}
	opts := ParseOptions(d.String("options"))
	if len(opts) < 2 || len(opts) > 10 {
		return app.Errorf("Give between 2 and 10 answers separated by `|`.")
	}
	answers := make([]discord.PollMedia, len(opts))
	for i, o := range opts {
		if len([]rune(o)) > 55 {
			return app.Errorf("Answers can be at most 55 characters (%q is too long).", o)
		}
		answers[i] = discord.PollMedia{Text: app.Ptr(o)}
	}
	hours := 24
	if h, ok := d.OptInt("hours"); ok {
		hours = h
	}
	question := d.String("question")
	return e.CreateMessage(discord.MessageCreate{
		Poll: &discord.PollCreate{
			Question:         discord.PollMedia{Text: &question},
			Answers:          answers,
			Duration:         hours,
			AllowMultiselect: d.Bool("multiple"),
		},
	})
}
