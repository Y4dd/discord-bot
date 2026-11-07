package birthdays

import (
	"testing"
	"time"
)

func TestNextTick(t *testing.T) {
	now := time.Date(2026, 3, 1, 8, 59, 30, 0, time.UTC)
	if got := NextTick(now); !got.Equal(time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("NextTick = %v", got)
	}
	if got := NextTick(time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)); !got.Equal(time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("NextTick on the hour = %v", got)
	}
}

func TestDueDateUsesServerTimezone(t *testing.T) {
	tokyo, err := time.LoadLocation("Asia/Tokyo") // UTC+9
	if err != nil {
		t.Skip(err)
	}
	now := time.Date(2026, 3, 1, 0, 30, 0, 0, time.UTC) // 09:30 Mar 1 in Tokyo, 00:30 in UTC
	if _, due := DueDate(now, time.UTC, ""); due {
		t.Error("UTC server should not be due at 00:30")
	}
	local, due := DueDate(now, tokyo, "")
	if !due || local.Day() != 1 {
		t.Errorf("Tokyo server should be due for Mar 1, got %v %v", local, due)
	}
	if _, due := DueDate(now, tokyo, "2026-03-01"); due {
		t.Error("already announced today")
	}
	// Bot was offline at 09:00: still announces later the same local day.
	if _, due := DueDate(time.Date(2026, 3, 1, 14, 0, 0, 0, time.UTC), time.UTC, "2026-02-28"); !due {
		t.Error("late run should still announce")
	}
}

func TestValidDate(t *testing.T) {
	if !ValidDate(2, 29) || !ValidDate(12, 31) {
		t.Error("valid dates rejected")
	}
	if ValidDate(2, 30) || ValidDate(4, 31) {
		t.Error("invalid dates accepted")
	}
}

func TestNextOccurrenceLeapDay(t *testing.T) {
	today := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	if got := nextOccurrence(today, 2, 29); !got.Equal(time.Date(2026, 2, 28, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("leap day in non-leap year = %v", got)
	}
	if got := nextOccurrence(time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), 1, 15); got.Year() != 2027 {
		t.Errorf("past date should roll to next year: %v", got)
	}
}
