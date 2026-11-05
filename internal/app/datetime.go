package app

import (
	"fmt"
	"strings"
	"time"
)

var startLayouts = []string{
	"2006-01-02 15:04",
	"2006-01-02t15:04", // input is lowercased before parsing
	"2006-01-02 3:04pm",
	"2006-01-02 3:04 pm",
	"2006-01-02 3pm",
	"2006/01/02 15:04",
}

// ParseDateTime parses a wall-clock date and time in loc, e.g. "2026-11-20 19:30" or "2026-11-20 7:30pm".
func ParseDateTime(s string, loc *time.Location) (time.Time, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, layout := range startLayouts {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("couldn't parse %q: use YYYY-MM-DD HH:MM (24h), e.g. 2026-11-20 19:30", s)
}
