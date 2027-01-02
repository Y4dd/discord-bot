package app

import (
	"context"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"
)

// LoadLocation returns the named IANA timezone, or UTC if tz is empty or unknown.
func LoadLocation(tz string) *time.Location {
	if tz == "" {
		return time.UTC
	}
	if loc, err := time.LoadLocation(tz); err == nil {
		return loc
	}
	return time.UTC
}

// ValidTimezone reports whether tz is a loadable IANA timezone name. Go also accepts "Local", which
// would mean wherever the bot happens to run.
func ValidTimezone(tz string) bool {
	_, err := time.LoadLocation(tz)
	return tz != "" && !strings.EqualFold(tz, "local") && err == nil
}

// Timezones lists every canonical timezone, for pickers.
func Timezones() []string { return append([]string{"UTC"}, allTimezones...) }

// TimezoneChoices returns autocomplete suggestions for a partially typed timezone or city.
// Popular zones are suggested first; any valid IANA name typed exactly is accepted too.
func TimezoneChoices(input string) []discord.AutocompleteChoice {
	input = strings.TrimSpace(input)
	// Users type "new york" or "buenos aires"; IANA names use underscores.
	query := strings.ReplaceAll(strings.ToLower(input), " ", "_")
	var choices []discord.AutocompleteChoice
	seen := map[string]bool{}
	add := func(tz string) {
		if len(choices) < 25 && !seen[tz] {
			seen[tz] = true
			choices = append(choices, discord.AutocompleteChoiceString{Name: tz, Value: tz})
		}
	}
	if query != "" && ValidTimezone(input) {
		add(input)
	}
	for _, list := range [][]string{commonTimezones, allTimezones} {
		for _, tz := range list {
			if query == "" || strings.Contains(strings.ToLower(tz), query) {
				add(tz)
			}
		}
		if query == "" {
			break // with no input, only suggest the popular ones
		}
	}
	return choices
}

// TimezoneAutocomplete serves TimezoneChoices for the named option (other focused options get no suggestions).
func TimezoneAutocomplete(option string) handler.AutocompleteHandler {
	return func(e *handler.AutocompleteEvent) error {
		if e.Data.Focused().Name != option {
			return e.AutocompleteResult(nil)
		}
		return e.AutocompleteResult(TimezoneChoices(e.Data.String(option)))
	}
}

var commonTimezones = []string{
	"UTC", "Europe/London", "Europe/Dublin", "Europe/Lisbon", "Europe/Paris", "Europe/Berlin", "Europe/Amsterdam",
	"Europe/Madrid", "Europe/Rome", "Europe/Stockholm", "Europe/Warsaw", "Europe/Athens", "Europe/Istanbul",
	"Europe/Moscow", "Africa/Cairo", "Africa/Lagos", "Africa/Johannesburg", "Asia/Dubai", "Asia/Riyadh",
	"Asia/Amman", "Asia/Jerusalem", "Asia/Tehran", "Asia/Karachi", "Asia/Kolkata", "Asia/Dhaka", "Asia/Bangkok",
	"Asia/Jakarta", "Asia/Singapore", "Asia/Manila", "Asia/Shanghai", "Asia/Hong_Kong", "Asia/Seoul", "Asia/Tokyo",
	"Australia/Perth", "Australia/Adelaide", "Australia/Sydney", "Pacific/Auckland", "America/St_Johns",
	"America/Halifax", "America/New_York", "America/Toronto", "America/Chicago", "America/Mexico_City",
	"America/Denver", "America/Phoenix", "America/Los_Angeles", "America/Vancouver", "America/Anchorage",
	"Pacific/Honolulu", "America/Sao_Paulo", "America/Argentina/Buenos_Aires", "America/Bogota", "America/Lima",
}

// TZSource says where a resolved timezone came from.
type TZSource int

const (
	TZServer   TZSource = iota // the server's /config timezone (or UTC)
	TZPersonal                 // the member's /timezone set
)

// UserTimezone resolves the timezone to interpret a member's typed dates in:
// their personal timezone if set, otherwise the server's default.
func (a *App) UserTimezone(ctx context.Context, guildID, userID snowflake.ID) (string, TZSource, error) {
	if a.Users != nil {
		tz, err := a.Users.Timezone(ctx, userID)
		if err != nil {
			return "", TZServer, err
		}
		if ValidTimezone(tz) {
			return tz, TZPersonal, nil
		}
	}
	cfg, err := a.Settings.Get(ctx, guildID)
	if err != nil {
		return "", TZServer, err
	}
	return cfg.TZName(), TZServer, nil
}
