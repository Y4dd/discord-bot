package modules

import (
	"regexp"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/config"
	"github.com/Y4dd/jester/internal/modules/core"
)

var nameRe = regexp.MustCompile(`^[-_\p{Ll}\p{N}]{1,32}$`)

// TestCommandDefinitions validates command definitions against Discord's limits,
// which would otherwise only surface as a 400 when syncing commands at startup.
func TestCommandDefinitions(t *testing.T) {
	mods := All(&app.App{Config: config.Config{ // turn on the optional commands
		SeerrSocket: "x", RequestUserIDs: []snowflake.ID{1}, OllamaSocket: "x",
	}})
	seen := map[string]string{}
	total := 0
	for _, m := range mods {
		// Registering must not panic (e.g. conflicting routes).
		m.Register(handler.New())
		for _, c := range m.Commands() {
			sc, ok := c.(discord.SlashCommandCreate)
			if !ok {
				continue
			}
			total++
			if prev, dup := seen[sc.Name]; dup {
				t.Errorf("command /%s defined by both %s and %s", sc.Name, prev, m.Name())
			}
			seen[sc.Name] = m.Name()
			checkNameDesc(t, "/"+sc.Name, sc.Name, sc.Description)
			checkOptions(t, "/"+sc.Name, sc.Options)
		}
	}
	checkHelp(t, mods)
	if total > 100 {
		t.Errorf("%d slash commands exceeds Discord's limit of 100", total)
	}
}

// checkHelp checks /help, which is built from the definitions, against Discord's embed limits.
func checkHelp(t *testing.T, mods []app.Module) {
	t.Helper()
	embed := core.HelpEmbed(mods, discord.PermissionsAll)
	total := len([]rune(embed.Title + embed.Description))
	for _, f := range embed.Fields {
		total += len([]rune(f.Name + f.Value))
		if n := len([]rune(f.Value)); n > 1024 {
			t.Errorf("/help: section %s has %d characters, Discord allows 1024", f.Name, n)
		}
	}
	if total > 5900 || len(embed.Fields) > 25 {
		t.Errorf("/help: %d characters in %d sections, Discord allows 6000 in 25", total, len(embed.Fields))
	}
	for _, f := range core.HelpEmbed(mods, discord.PermissionSendMessages).Fields {
		if strings.Contains(f.Value, "`/ban`") || strings.Contains(f.Value, "`/config`") {
			t.Errorf("/help shows staff commands to everyone: %s", f.Value)
		}
	}
}

func checkNameDesc(t *testing.T, path, name, desc string) {
	t.Helper()
	if !nameRe.MatchString(name) {
		t.Errorf("%s: invalid name %q", path, name)
	}
	if n := len([]rune(desc)); n < 1 || n > 100 {
		t.Errorf("%s: description length %d not in 1..100", path, n)
	}
}

func checkOptions(t *testing.T, path string, opts []discord.ApplicationCommandOption) {
	t.Helper()
	if len(opts) > 25 {
		t.Errorf("%s: %d options exceeds 25", path, len(opts))
	}
	names := map[string]bool{}
	seenOptional := false
	for _, o := range opts {
		var name, desc string
		required, isSub := false, false
		switch v := o.(type) {
		case discord.ApplicationCommandOptionSubCommand:
			name, desc, isSub = v.Name, v.Description, true
			checkOptions(t, path+" "+name, v.Options)
		case discord.ApplicationCommandOptionSubCommandGroup:
			name, desc, isSub = v.Name, v.Description, true
			sub := make([]discord.ApplicationCommandOption, len(v.Options))
			for i := range v.Options {
				sub[i] = v.Options[i]
			}
			checkOptions(t, path+" "+name, sub)
		case discord.ApplicationCommandOptionString:
			name, desc, required = v.Name, v.Description, v.Required
			if len(v.Choices) > 25 || (v.Autocomplete && len(v.Choices) > 0) {
				t.Errorf("%s %s: bad choices/autocomplete", path, name)
			}
		case discord.ApplicationCommandOptionInt:
			name, desc, required = v.Name, v.Description, v.Required
			if len(v.Choices) > 25 || (v.Autocomplete && len(v.Choices) > 0) {
				t.Errorf("%s %s: bad choices/autocomplete", path, name)
			}
		case discord.ApplicationCommandOptionBool:
			name, desc, required = v.Name, v.Description, v.Required
		case discord.ApplicationCommandOptionUser:
			name, desc, required = v.Name, v.Description, v.Required
		case discord.ApplicationCommandOptionChannel:
			name, desc, required = v.Name, v.Description, v.Required
		case discord.ApplicationCommandOptionRole:
			name, desc, required = v.Name, v.Description, v.Required
		default:
			t.Errorf("%s: unhandled option type %T", path, o)
			continue
		}
		checkNameDesc(t, path+" "+name, name, desc)
		if names[name] {
			t.Errorf("%s: duplicate option %q", path, name)
		}
		names[name] = true
		// Discord requires all required options to come before optional ones.
		if !isSub {
			if required && seenOptional {
				t.Errorf("%s: required option %q after an optional one", path, name)
			}
			if !required {
				seenOptional = true
			}
		}
	}
}
