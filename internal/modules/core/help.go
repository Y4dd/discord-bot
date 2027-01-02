package core

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"

	"github.com/Y4dd/jester/internal/app"
)

func (m *Module) help(_ discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	embed := HelpEmbed(m.Modules, e.Member().Permissions)
	if gw := e.Client().Gateway; gw != nil {
		embed.Footer = &discord.EmbedFooter{Text: "Latency: " + gw.Latency().Round(time.Millisecond).String()}
	}
	return e.CreateMessage(discord.MessageCreate{Embeds: []discord.Embed{embed}, Flags: discord.MessageFlagEphemeral})
}

// HelpEmbed lists the server commands someone with perms can use, from the command definitions themselves.
func HelpEmbed(mods []app.Module, perms discord.Permissions) discord.Embed {
	embed := discord.Embed{Title: "Jester", Color: app.ColorInfo,
		Description: "Music, events, moderation and community tools. Only the commands you can use are listed."}
	if perms.Has(discord.PermissionManageGuild) {
		embed.Description += "\nNew here? Run `/setup` first."
	}
	for _, mod := range mods {
		var b strings.Builder
		for _, c := range mod.Commands() {
			sc, ok := c.(discord.SlashCommandCreate)
			if !ok || slices.Equal(sc.Contexts, app.DMOnly) {
				continue
			}
			if need := sc.DefaultMemberPermissions.Or(nil); need != nil && !perms.Has(*need) {
				continue
			}
			fmt.Fprintf(&b, "`/%s` %s\n", sc.Name, sc.Description)
		}
		if b.Len() > 0 {
			embed.Fields = append(embed.Fields, discord.EmbedField{Name: sectionTitle(mod.Name()), Value: b.String()})
		}
	}
	return embed
}

func sectionTitle(module string) string {
	switch module {
	case "core":
		return "General"
	case "ai":
		return "AI"
	}
	return strings.ToUpper(module[:1]) + module[1:]
}
