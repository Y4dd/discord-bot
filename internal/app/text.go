package app

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
)

// Truncate shortens s to at most n characters, ending in "…" if anything was cut.
func Truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// Plural returns the "s" for a count of n.
func Plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// Pager returns Previous/Next buttons that open "<path>/<page>", or nothing if there is only one page.
func Pager(path string, page, pages int) []discord.LayoutComponent {
	if pages <= 1 {
		return nil
	}
	prev := discord.NewSecondaryButton("◀ Previous", fmt.Sprintf("%s/%d", path, page-1))
	next := discord.NewSecondaryButton("Next ▶", fmt.Sprintf("%s/%d", path, page+1))
	return []discord.LayoutComponent{discord.NewActionRow(prev.WithDisabled(page <= 1), next.WithDisabled(page >= pages))}
}

// NumberedChoices answers an autocomplete for option with the rows (id, name) that match what was typed, and closes them.
func NumberedChoices(e *handler.AutocompleteEvent, rows *sql.Rows, option string) error {
	defer rows.Close()
	query := strings.ToLower(strings.TrimSpace(e.Data.String(option)))
	var choices []discord.AutocompleteChoice
	for rows.Next() && len(choices) < 25 { // Discord's limits are 25 choices of 100 characters
		var id int
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return err
		}
		if name = fmt.Sprintf("#%d %s", id, name); strings.Contains(strings.ToLower(name), query) {
			choices = append(choices, discord.AutocompleteChoiceInt{Name: Truncate(name, 100), Value: id})
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return e.AutocompleteResult(choices)
}
