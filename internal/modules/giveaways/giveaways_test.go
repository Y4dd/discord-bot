package giveaways

import (
	"testing"

	"github.com/disgoorg/snowflake/v2"
)

func TestPick(t *testing.T) {
	pool := []snowflake.ID{1, 2, 3, 4, 5}
	for range 50 {
		got := pick(pool, 3, []snowflake.ID{1, 2})
		if len(got) != 3 {
			t.Fatalf("want 3 winners, got %v", got)
		}
		seen := map[snowflake.ID]bool{}
		for _, id := range got {
			if id == 1 || id == 2 {
				t.Fatalf("excluded user won: %v", got)
			}
			if seen[id] {
				t.Fatalf("duplicate winner: %v", got)
			}
			seen[id] = true
		}
	}
	if got := pick(pool, 10, nil); len(got) != 5 {
		t.Fatalf("more winners than entrants: %v", got)
	}
	if got := pick(nil, 1, nil); len(got) != 0 {
		t.Fatalf("empty pool: %v", got)
	}
}
