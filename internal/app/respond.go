package app

import (
	"fmt"
	"log/slog"
	"strings"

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

// ErrorHandler returns the mux error handler. Every failure is explained to the user privately;
// unexpected ones are logged with a reference code shown to the user.
func ErrorHandler(logger *slog.Logger) handler.ErrorHandler {
	return func(e *handler.InteractionEvent, err error) {
		action := actionName(e)
		ex := Explain(err)
		ref := ""
		if ex.Internal {
			ref = newRef()
			logger.Error("interaction failed", slog.String("ref", ref), slog.String("action", action), slog.Any("err", err),
				slog.String("guild", fmt.Sprint(e.GuildID())), slog.String("user", e.User().ID.String()))
		} else {
			logger.Debug("interaction refused", slog.String("action", action), slog.Any("err", err))
		}
		if e.Type() == discord.InteractionTypeAutocomplete {
			_ = e.AutocompleteResult(nil) // autocomplete can't show messages
			return
		}
		embed := discord.Embed{Title: "Couldn't " + action, Description: ex.Message, Color: ColorError}
		if ex.Hint != "" {
			embed.Fields = []discord.EmbedField{{Name: "What you can do", Value: ex.Hint}}
		}
		if ref != "" {
			embed.Footer = &discord.EmbedFooter{Text: "Reference: " + ref}
		}
		reply := discord.MessageCreate{Embeds: []discord.Embed{embed}, Flags: discord.MessageFlagEphemeral, AllowedMentions: &discord.AllowedMentions{}}
		if err := e.CreateMessage(reply); err == nil {
			return
		}
		// Already acknowledged: remove our "thinking…" placeholder (it may be public) and answer privately.
		removePlaceholder(e)
		if _, err := e.Client().Rest.CreateFollowupMessage(e.ApplicationID(), e.Token(), reply); err != nil {
			logger.Debug("could not deliver error reply", slog.Any("err", err))
		}
	}
}

// removePlaceholder deletes a deferred "thinking…" response. For components, the original response
// may instead be the message the button lives on (after a deferred update), which must never be deleted.
func removePlaceholder(e *handler.InteractionEvent) {
	if ci, ok := e.Interaction.(discord.ComponentInteraction); ok {
		resp, err := e.GetInteractionResponse()
		if err != nil || resp.ID == ci.Message.ID {
			return
		}
	}
	_ = e.DeleteInteractionResponse()
}

// actionName describes the interaction for an error title, e.g. "run /event create" or "use that button".
func actionName(e *handler.InteractionEvent) string {
	switch i := e.Interaction.(type) {
	case discord.ApplicationCommandInteraction:
		if d, ok := i.Data.(discord.SlashCommandInteractionData); ok {
			return "run /" + strings.TrimPrefix(strings.ReplaceAll(d.CommandPath(), "/", " "), " ")
		}
		return "run that command"
	case discord.ComponentInteraction:
		if i.Data.Type() == discord.ComponentTypeButton {
			return "use that button"
		}
		return "use that menu"
	case discord.ModalSubmitInteraction:
		return "submit that form"
	}
	return "do that"
}

// RequireCanPost refuses members who may not write in the current channel, so they can't have the bot post for them.
func RequireCanPost(e *handler.CommandEvent) error {
	need := discord.PermissionSendMessages
	switch e.Channel().Type() {
	case discord.ChannelTypeGuildNewsThread, discord.ChannelTypeGuildPublicThread, discord.ChannelTypeGuildPrivateThread:
		need = discord.PermissionSendMessagesInThreads
	}
	// Discord computes these for the current channel.
	if member := e.Member(); member == nil || !member.Permissions.Has(need) {
		return Errorf("You can't send messages in this channel, so I can't post here for you.")
	}
	return nil
}

// RequireGuild returns an error when the interaction is not in a guild.
func RequireGuild(e *handler.InteractionEvent) error {
	if e.GuildID() == nil {
		return Errorf("This command can only be used in a server.")
	}
	return nil
}
