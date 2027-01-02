package events

import (
	"testing"
	"time"
)

func testLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Skipf("tzdata unavailable: %v", err)
	}
	return loc
}

func TestNormalizeRecurrence(t *testing.T) {
	// Tuesday 2026-11-10 is the 2nd Tuesday of the month.
	start := time.Date(2026, 11, 10, 19, 0, 0, 0, time.UTC)
	cases := map[string]string{
		"":                           "",
		"none":                       "",
		"Weekly":                     "FREQ=WEEKLY",
		"biweekly":                   "FREQ=WEEKLY;INTERVAL=2",
		"monthly-nth":                "FREQ=MONTHLY;BYDAY=+2TU",
		"rrule:freq=weekly;byday=mo": "FREQ=WEEKLY;BYDAY=MO",
		"FREQ=YEARLY;BYDAY=20MO":     "FREQ=YEARLY;BYDAY=20MO",
	}
	for in, want := range cases {
		got, err := NormalizeRecurrence(in, start)
		if err != nil || got != want {
			t.Errorf("NormalizeRecurrence(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	// 5th Thursday → "last Thursday"
	if got, _ := NormalizeRecurrence("monthly-nth", time.Date(2026, 10, 29, 0, 0, 0, 0, time.UTC)); got != "FREQ=MONTHLY;BYDAY=-1TH" {
		t.Errorf("5th weekday = %q", got)
	}
	for _, bad := range []string{"fortnightly", "FREQ=HOURLY", "DTSTART:20260101T000000Z;FREQ=DAILY", "FREQ=NOPE",
		"FREQ=MONTHLY;BYDAY=+9MO", "FREQ=YEARLY;BYMONTH=1;BYDAY=-9MO"} {
		if _, err := NormalizeRecurrence(bad, start); err == nil {
			t.Errorf("NormalizeRecurrence(%q) expected error", bad)
		}
	}
}

func TestNextOccurrenceKeepsWallClockAcrossDST(t *testing.T) {
	loc := testLoc(t, "America/New_York")
	// Weekly at 19:00 local; DST ends 2026-11-01 in the US.
	start := time.Date(2026, 10, 25, 19, 0, 0, 0, loc)
	next, ok, err := NextOccurrence("FREQ=WEEKLY", start, start)
	if err != nil || !ok {
		t.Fatalf("NextOccurrence: %v %v", ok, err)
	}
	if next.In(loc).Hour() != 19 || next.In(loc).Day() != 1 {
		t.Fatalf("next = %v, want Nov 1 19:00 local", next.In(loc))
	}
	if got := next.Sub(start); got != 7*24*time.Hour+time.Hour {
		t.Fatalf("elapsed = %v, want 169h across DST end", got)
	}
}

func TestNextOccurrenceSkipsMissed(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	// Bot was offline for weeks: next is computed relative to "now", not the last occurrence.
	now := time.Date(2026, 1, 20, 13, 0, 0, 0, time.UTC)
	next, ok, _ := NextOccurrence("FREQ=DAILY", start, now)
	if !ok || !next.Equal(time.Date(2026, 1, 21, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("next = %v", next)
	}
}

func TestNextOccurrenceEnds(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	last := time.Date(2026, 1, 3, 12, 0, 0, 0, time.UTC)
	if _, ok, _ := NextOccurrence("FREQ=DAILY;COUNT=3", start, last); ok {
		t.Fatal("series with COUNT=3 should end after the third occurrence")
	}
	if _, ok, _ := NextOccurrence("", start, start); ok {
		t.Fatal("one-off events have no next occurrence")
	}
}

func TestParseStart(t *testing.T) {
	loc := testLoc(t, "Europe/Berlin")
	for _, in := range []string{"2026-11-20 19:30", "2026-11-20T19:30", "2026-11-20 7:30pm", "2026-11-20 7:30 PM"} {
		got, err := ParseStart(in, loc)
		if err != nil || got.Hour() != 19 || got.Minute() != 30 || got.Location() != loc {
			t.Errorf("ParseStart(%q) = %v, %v", in, got, err)
		}
	}
	if _, err := ParseStart("next friday", loc); err == nil {
		t.Error("expected error")
	}
}

func TestDescribeRecurrence(t *testing.T) {
	cases := map[string]string{
		"":                        "One-off",
		"FREQ=WEEKLY;INTERVAL=2":  "Every 2 weeks",
		"FREQ=MONTHLY;BYDAY=-1FR": "Monthly on the last Friday",
		"FREQ=WEEKLY;BYDAY=MO,WE": "`FREQ=WEEKLY;BYDAY=MO,WE`",
	}
	for in, want := range cases {
		if got := DescribeRecurrence(in); got != want {
			t.Errorf("DescribeRecurrence(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestRepeatOptionsAreValidPresets(t *testing.T) {
	start := time.Date(2026, 11, 10, 19, 0, 0, 0, time.UTC)
	if len(repeatOptions) > 25 {
		t.Fatalf("select menus allow at most 25 options, have %d", len(repeatOptions))
	}
	for _, o := range repeatOptions {
		rule, err := NormalizeRecurrence(o.value, start)
		if err != nil {
			t.Errorf("option %q: %v", o.value, err)
		}
		if (o.value == "none") != (rule == "") {
			t.Errorf("option %q normalized to %q", o.value, rule)
		}
		if len(o.label) > 100 || len(o.desc) > 100 {
			t.Errorf("option %q label/description too long", o.value)
		}
	}
}
