package moderation

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
)

// This file holds the changes to existing cases, shared by the slash commands and the web dashboard. Each is
// posted to the mod log, and nobody can change their own record.

var errOwnRecord = app.Errorf("You can't change your own record. Ask another moderator.")

// RevokeWarning revokes one warning.
func RevokeWarning(ctx context.Context, a *app.App, guildID snowflake.ID, caseNo int, by snowflake.ID) (*Case, error) {
	cases := NewCaseStore(a.DB)
	c, err := cases.Get(ctx, guildID, caseNo)
	if err != nil {
		return nil, err
	}
	if c != nil && c.TargetID == by {
		return nil, errOwnRecord
	}
	if c, err = cases.RevokeWarning(ctx, guildID, caseNo); err != nil {
		return nil, app.Errorf("Case #%d can't be revoked: %v.", caseNo, err)
	}
	logEdit(ctx, a, guildID, "Warning revoked", fmt.Sprintf("%s revoked warning #%d of %s.\nIt said: %s",
		discord.UserMention(by), caseNo, discord.UserMention(c.TargetID), c.Reason))
	return c, nil
}

// ClearWarnings revokes all active warnings of a user and returns how many there were.
func ClearWarnings(ctx context.Context, a *app.App, guildID, userID, by snowflake.ID) (int64, error) {
	if userID == by {
		return 0, errOwnRecord
	}
	n, err := NewCaseStore(a.DB).ClearWarnings(ctx, guildID, userID)
	if err == nil && n > 0 {
		logEdit(ctx, a, guildID, "Warnings cleared", fmt.Sprintf("%s revoked %d warning%s of %s.",
			discord.UserMention(by), n, app.Plural(int(n)), discord.UserMention(userID)))
	}
	return n, err
}

// ChangeReason replaces the reason of a case.
func ChangeReason(ctx context.Context, a *app.App, guildID snowflake.ID, caseNo int, reason string, by snowflake.ID) error {
	cases := NewCaseStore(a.DB)
	c, err := cases.Get(ctx, guildID, caseNo)
	if err != nil {
		return err
	}
	if c == nil {
		return app.Errorf("Case #%d not found.", caseNo)
	}
	if c.TargetID == by {
		return errOwnRecord
	}
	if err := cases.UpdateReason(ctx, guildID, caseNo, reason); err != nil {
		return err
	}
	logEdit(ctx, a, guildID, "Case reason changed", fmt.Sprintf("%s changed the reason of case #%d.\nBefore: %s\nNow: %s",
		discord.UserMention(by), caseNo, c.Reason, reason))
	return nil
}

func logEdit(ctx context.Context, a *app.App, guildID snowflake.ID, title, text string) {
	postLog(ctx, a, guildID, discord.Embed{Title: title, Description: text, Color: app.ColorInfo})
}

func postLog(ctx context.Context, a *app.App, guildID snowflake.ID, embed discord.Embed) {
	cfg, err := a.Settings.Get(ctx, guildID)
	if err != nil || cfg.ModLogChannel == 0 {
		return
	}
	if _, err := a.Client.Rest.CreateMessage(cfg.ModLogChannel, discord.MessageCreate{
		Embeds:          []discord.Embed{embed},
		AllowedMentions: &discord.AllowedMentions{},
	}); err != nil {
		a.Logger.Warn("post mod log", slog.Any("err", err), slog.String("guild", guildID.String()))
	}
}
