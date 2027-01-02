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

// ParseDateTime parses a wall-clock date and time in loc, e.g. "2026-11-20 19:30", "tomorrow 9am", "friday 19:30" or
// "19:30". The last two mean the next time it is that day and time.
func ParseDateTime(s string, loc *time.Location, now time.Time) (time.Time, error) {
	words := strings.Fields(strings.ToLower(s))
	s = strings.Join(slices.DeleteFunc(words, func(w string) bool { return w == "at" || w == "on" }), " ") // "on friday at 9am"
	now = now.In(loc)
	on := func(days int, clock string) string {
		return now.AddDate(0, 0, days).Format(time.DateOnly) + " " + clock
	}
	tries := []string{s, on(0, s), on(1, s)}
	if clock, ok := strings.CutPrefix(s, "today "); ok {
		tries = []string{on(0, clock)}
	} else if clock, ok := strings.CutPrefix(s, "tomorrow "); ok {
		tries = []string{on(1, clock)}
	} else if day, clock, _ := strings.Cut(s, " "); len(day) >= 3 { // "fri", "thurs"
		for d := time.Sunday; d <= time.Saturday; d++ {
			if strings.HasPrefix(strings.ToLower(d.String()), day) {
				days := int(d - now.Weekday()) // below 0 has passed, so the week after is used
				tries = []string{"", on(days, clock), on(days+7, clock)}
			}
		}
	}
	for i, try := range tries {
		for _, layout := range startLayouts {
			t, err := time.ParseInLocation(layout, try, loc)
			if err == nil && (i != 1 || t.After(now)) { // 1: today, but that time has passed
				return t, nil
			}
		}
	}
	return time.Time{}, fmt.Errorf("couldn't parse %q: use YYYY-MM-DD HH:MM (24h), e.g. 2026-11-20 19:30, or a time like 19:30, tomorrow 9am or friday 19:30", s)
}
