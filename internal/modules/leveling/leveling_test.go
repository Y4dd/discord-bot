package leveling

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/amjadw/discord-bot/internal/app"
	"github.com/amjadw/discord-bot/internal/db"
)

func TestAwardCooldown(t *testing.T) {
	ctx := context.Background()
	conn, err := db.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	m := New(&app.App{DB: conn})

	now := time.Unix(1_700_000_000, 0)
	xp, ok, err := m.award(ctx, 1, 2, 20, now)
	if err != nil || !ok || xp != 20 {
		t.Fatalf("first award = %d %v %v", xp, ok, err)
	}
	// Same second and within cooldown: no XP.
	for _, at := range []time.Time{now, now.Add(30 * time.Second)} {
		if xp, ok, _ := m.award(ctx, 1, 2, 20, at); ok {
			t.Fatalf("award during cooldown at %v = %d %v", at, xp, ok)
		}
	}
	if xp, ok, _ := m.award(ctx, 1, 2, 15, now.Add(61*time.Second)); !ok || xp != 35 {
		t.Fatalf("award after cooldown = %d %v", xp, ok)
	}
	var msgs int
	if err := conn.QueryRow(`SELECT messages FROM member_xp`).Scan(&msgs); err != nil || msgs != 4 {
		t.Fatalf("messages = %d, %v", msgs, err)
	}
}
