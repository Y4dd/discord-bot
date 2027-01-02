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

func TestFormatDuration(t *testing.T) {
	cases := map[time.Duration]string{
		30 * time.Second:             "30s",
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
