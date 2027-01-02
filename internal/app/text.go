package app

import (
	"fmt"

	"github.com/disgoorg/disgo/discord"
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
