package app

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

var startLayouts = []string{
	"2006-01-02 15:04",
	"2006-01-02t15:04", // input is lowercased before parsing
	"2006-01-02 3:04pm",
	"2006-01-02 3:04 pm",
	"2006-01-02 3pm",
	"2006-01-02 3 pm",
	"2006/01/02 15:04",
}

// ParseDateTime parses a wall-clock date and time in loc, e.g. "2026-11-20 19:30", "tomorrow 9am" or "19:30", which
// is the next time it is half past seven.
func ParseDateTime(s string, loc *time.Location, now time.Time) (time.Time, error) {
	words := strings.Fields(strings.ToLower(s))
	s = strings.Join(slices.DeleteFunc(words, func(w string) bool { return w == "at" }), " ") // "tomorrow at 9am"
	now = now.In(loc)
	on := func(days int, clock string) string {
		return now.AddDate(0, 0, days).Format(time.DateOnly) + " " + clock
	}
	tries := []string{s, on(0, s), on(1, s)}
	if clock, ok := strings.CutPrefix(s, "today "); ok {
		tries = []string{on(0, clock)}
	} else if clock, ok := strings.CutPrefix(s, "tomorrow "); ok {
		tries = []string{on(1, clock)}
	}
	for i, try := range tries {
		for _, layout := range startLayouts {
			t, err := time.ParseInLocation(layout, try, loc)
			if err == nil && (i != 1 || t.After(now)) { // 1: a time without a day that has passed today
				return t, nil
			}
		}
	}
	return time.Time{}, fmt.Errorf("couldn't parse %q: use YYYY-MM-DD HH:MM (24h), e.g. 2026-11-20 19:30, or a time like 19:30 or tomorrow 9am", s)
}
