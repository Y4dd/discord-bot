package birthdays

import (
	"testing"
	"time"
)

func TestNextAnnouncement(t *testing.T) {
	before := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)
	if got := NextAnnouncement(before); !got.Equal(time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("before 9: %v", got)
	}
	at := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	if got := NextAnnouncement(at); !got.Equal(time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("at 9: %v", got)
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
