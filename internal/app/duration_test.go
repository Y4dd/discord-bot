package app

import (
	"testing"
	"time"
)

func TestParseDuration(t *testing.T) {
	cases := map[string]time.Duration{
		"10m":        10 * time.Minute,
		"1h30m":      90 * time.Minute,
		"2d":         48 * time.Hour,
		"1w 3d":      10 * 24 * time.Hour,
		"90 minutes": 90 * time.Minute,
		" 1H, 5S ":   time.Hour + 5*time.Second,
	}
	for in, want := range cases {
		got, err := ParseDuration(in)
		if err != nil || got != want {
			t.Errorf("ParseDuration(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "abc", "10", "5y", "m10", "0m", "11000d", "99999999999999w", "9999999d 9999999d"} {
		if _, err := ParseDuration(bad); err == nil {
			t.Errorf("ParseDuration(%q) expected error", bad)
		}
	}
}

func TestParseDateTime(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	// Half past midnight on the day the clocks change, when it is still the day before in UTC.
	now := time.Date(2026, 10, 25, 0, 30, 0, 0, berlin).UTC()
	for in, want := range map[string]string{
		"2026-11-20 19:30":    "2026-11-20 19:30",
		"2026-11-20 at  7pm":  "2026-11-20 19:00",
		"2026-10-24 19:30":    "2026-10-24 19:30", // callers say that it has passed
		"19:30":               "2026-10-25 19:30",
		"00:15":               "2026-10-26 00:15",
		"0:30":                "2026-10-26 00:30",
		"7pm":                 "2026-10-25 19:00",
		"at 7 PM":             "2026-10-25 19:00",
		"today 00:15":         "2026-10-25 00:15",
		"Tomorrow 9am":        "2026-10-26 09:00",
		" tomorrow  at 9:05 ": "2026-10-26 09:05",
		"Friday 19:00":        "2026-10-30 19:00",
		"on sat at 7pm":       "2026-10-31 19:00",
		"thurs 9am":           "2026-10-29 09:00",
		"sunday 19:00":        "2026-10-25 19:00",
		"sunday 00:15":        "2026-11-01 00:15",
	} {
		if got, err := ParseDateTime(in, berlin, now); err != nil || got.Format("2006-01-02 15:04") != want {
			t.Errorf("ParseDateTime(%q) = %v, %v; want %s", in, got, err, want)
		}
	}
	// On a Thursday, earlier weekdays are next week's.
	if got, err := ParseDateTime("monday 9am", berlin, time.Date(2026, 10, 29, 12, 0, 0, 0, berlin)); err != nil || got.Format(time.DateOnly) != "2026-11-02" {
		t.Errorf("monday 9am = %v, %v", got, err)
	}
	for _, bad := range []string{"", "tomorrow", "today", "9", "25:00", "tomorrow 2026-11-20 19:30", "next friday", "friday", "fr 19:00", "fridays 19:00", "friday 2026-11-20 19:30"} {
		if got, err := ParseDateTime(bad, berlin, now); err == nil {
			t.Errorf("ParseDateTime(%q) = %v, want an error", bad, got)
		}
	}
}

func TestFormatDuration(t *testing.T) {
	cases := map[time.Duration]string{
		0:                            "0s",
		30 * time.Second:             "30s",
		90 * time.Second:             "1m 30s",
		90 * time.Minute:             "1h 30m",
		26*time.Hour + 5*time.Minute: "1d 2h 5m",
		7 * 24 * time.Hour:           "7d",
	}
	for in, want := range cases {
		if got := FormatDuration(in); got != want {
			t.Errorf("FormatDuration(%v) = %q; want %q", in, got, want)
		}
	}
}
