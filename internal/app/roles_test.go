package app

import "testing"

func TestRender(t *testing.T) {
	got := Render("Hi {user}, welcome to {server}! #{count} {unknown}", map[string]string{
		"user": "<@1>", "server": "Gophers", "count": "42",
	})
	if want := "Hi <@1>, welcome to Gophers! #42 {unknown}"; got != want {
		t.Fatalf("Render = %q, want %q", got, want)
	}
}

func TestParseEmoji(t *testing.T) {
	if e, ok := ParseEmoji("🎮"); !ok || e.Name != "🎮" || e.ID != 0 {
		t.Errorf("unicode emoji: %+v %v", e, ok)
	}
	if e, ok := ParseEmoji("<:pog:123456789012345678>"); !ok || e.Name != "pog" || e.ID != 123456789012345678 || e.Animated {
		t.Errorf("custom emoji: %+v %v", e, ok)
	}
	if e, ok := ParseEmoji("<a:dance:123456789012345678>"); !ok || !e.Animated {
		t.Errorf("animated emoji: %+v %v", e, ok)
	}
	if _, ok := ParseEmoji("1️⃣"); !ok {
		t.Error("the keycap 1 is an emoji")
	}
	for _, bad := range []string{"", "not an emoji at all", "hello", "<:broken:abc>", "1", "!"} {
		if _, ok := ParseEmoji(bad); ok {
			t.Errorf("ParseEmoji(%q) should fail", bad)
		}
	}
}
