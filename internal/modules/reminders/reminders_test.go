package reminders

import (
	"testing"
	"time"
)

func TestParseWhen(t *testing.T) {
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	cases := map[string]time.Time{
		"2h30m":            now.Add(150 * time.Minute),
		"in 3 days":        now.Add(72 * time.Hour),
		"tomorrow 9am":     time.Date(2026, 11, 6, 9, 0, 0, 0, time.UTC),
		"2026-12-01 09:00": time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
	}
	for in, want := range cases {
		got, err := ParseWhen(in, time.UTC, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("ParseWhen(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := ParseWhen("tomorrow-ish", time.UTC, now); err == nil {
		t.Error("expected error")
	}
}
