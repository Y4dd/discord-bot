package app

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/disgo/rest"
)

// runCommand sends /boom through the real router and returns the reply the user would get.
func runCommand(t *testing.T, h handler.SlashCommandHandler) discord.MessageCreate {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	r := NewRouter(context.Background(), logger)
	r.SlashCommand("/boom", h)

	i, err := discord.UnmarshalInteraction([]byte(`{"id":"1","application_id":"2","type":2,"token":"t","version":1,
		"channel":{"id":"4","type":0},"user":{"id":"3","username":"u"},"data":{"id":"5","name":"boom","type":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	replies := make(chan discord.MessageCreate, 1)
	r.OnEvent(&events.InteractionCreate{
		GenericEvent: events.NewGenericEvent(&bot.Client{Logger: logger}, 0, 0),
		Interaction:  i,
		Respond: func(_ discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			replies <- data.(discord.MessageCreate)
			return nil
		},
	})
	select {
	case m := <-replies:
		return m
	case <-time.After(5 * time.Second):
		t.Fatal("the user got no reply")
		panic("unreachable")
	}
}

func TestRouterExplainsReturnedErrors(t *testing.T) {
	m := runCommand(t, func(discord.SlashCommandInteractionData, *handler.CommandEvent) error {
		return Errorf("You need the DJ role.")
	})
	if got := m.Embeds[0].Description; got != "You need the DJ role." {
		t.Errorf("reply = %q", got)
	}
}

func TestRouterSurvivesPanics(t *testing.T) {
	m := runCommand(t, func(discord.SlashCommandInteractionData, *handler.CommandEvent) error {
		panic("secret detail")
	})
	embed := m.Embeds[0]
	if embed.Footer == nil || !strings.HasPrefix(embed.Footer.Text, "Reference: ") {
		t.Error("reply has no reference code")
	}
	if strings.Contains(embed.Description, "secret detail") {
		t.Error("panic value leaked to the user")
	}
}
