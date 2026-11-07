package app

import "testing"

func TestAllTimezonesLoad(t *testing.T) {
	for _, list := range [][]string{commonTimezones, allTimezones} {
		for _, tz := range list {
			if !ValidTimezone(tz) {
				t.Errorf("%s does not load", tz)
			}
		}
	}
}

func TestTimezoneChoices(t *testing.T) {
	names := func(input string) []string {
		var out []string
		for _, c := range TimezoneChoices(input) {
			out = append(out, c.ChoiceName())
		}
		return out
	}
	if got := names(""); len(got) == 0 || len(got) > 25 || got[0] != "UTC" {
		t.Errorf("empty query = %v", got)
	}
	for in, want := range map[string]string{"amman": "Asia/Amman", "new york": "America/New_York", "baghdad": "Asia/Baghdad"} {
		got := names(in)
		if len(got) == 0 || got[0] != want {
			t.Errorf("%q = %v, want %s first", in, got, want)
		}
	}
	if got := names("Etc/GMT+3"); len(got) == 0 || got[0] != "Etc/GMT+3" {
		t.Errorf("exact IANA name not accepted: %v", got)
	}
	if got := names("local"); len(got) != 0 {
		t.Errorf("\"local\" should not be suggested: %v", got)
	}
}
