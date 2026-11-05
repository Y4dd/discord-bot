package app

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
)

// Embed colours used across modules.
const (
	ColorInfo    = 0x5865F2
	ColorSuccess = 0x57F287
	ColorWarn    = 0xFEE75C
	ColorError   = 0xED4245
)

// UserError is an error whose message is safe to show to the invoking user.
type UserError struct{ Msg string }

func (e *UserError) Error() string { return e.Msg }

// Errorf builds a UserError.
func Errorf(format string, args ...any) error {
	return &UserError{Msg: fmt.Sprintf(format, args...)}
}

// Ephemeral builds an ephemeral plain-text reply.
func Ephemeral(format string, args ...any) discord.MessageCreate {
	return discord.MessageCreate{Content: fmt.Sprintf(format, args...), Flags: discord.MessageFlagEphemeral}
}

// Success builds an ephemeral green embed reply.
func Success(format string, args ...any) discord.MessageCreate {
	return discord.MessageCreate{
		Embeds: []discord.Embed{{Description: "✅ " + fmt.Sprintf(format, args...), Color: ColorSuccess}},
		Flags:  discord.MessageFlagEphemeral,
	}
}

// ErrorHandler returns the mux error handler: user errors are shown, others are logged.
func ErrorHandler(logger *slog.Logger) handler.ErrorHandler {
	return func(e *handler.InteractionEvent, err error) {
		msg := "Something went wrong while handling that. Please try again."
		var ue *UserError
		if errors.As(err, &ue) {
			msg = ue.Msg
		} else {
			logger.Error("interaction handler failed",
				slog.Any("err", err),
				slog.String("guild", fmt.Sprint(e.GuildID())),
				slog.Int("type", int(e.Type())))
		}
		reply := discord.MessageCreate{
			Embeds: []discord.Embed{{Description: "❌ " + msg, Color: ColorError}},
			Flags:  discord.MessageFlagEphemeral,
		}
		// If the interaction was already acknowledged (deferred), fall back to a followup.
		if err := e.CreateMessage(reply); err != nil {
			if _, err := e.Client().Rest.CreateFollowupMessage(e.ApplicationID(), e.Token(), reply); err != nil {
				logger.Debug("could not deliver error reply", slog.Any("err", err))
			}
		}
	}
}

// RequireGuild returns an error when the interaction is not in a guild.
func RequireGuild(e *handler.InteractionEvent) error {
	if e.GuildID() == nil {
		return Errorf("This command can only be used in a server.")
	}
	return nil
}
