package app

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Y4dd/discord-bot/internal/db"
	"github.com/Y4dd/discord-bot/internal/guildcfg"
	"github.com/Y4dd/discord-bot/internal/usercfg"
)

func TestUserTimezoneFallback(t *testing.T) {
	ctx := context.Background()
	conn, err := db.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	a := &App{Settings: guildcfg.NewStore(conn), Users: usercfg.NewStore(conn)}

	check := func(want string, wantSrc TZSource) {
		t.Helper()
		tz, src, err := a.UserTimezone(ctx, 1, 2)
		if err != nil || tz != want || src != wantSrc {
			t.Fatalf("UserTimezone = %q %v %v; want %q %v", tz, src, err, want, wantSrc)
		}
	}
	check("UTC", TZServer) // nothing configured
	if _, err := a.Settings.Update(ctx, 1, func(s *guildcfg.Settings) { s.Timezone = "Europe/Berlin" }); err != nil {
		t.Fatal(err)
	}
	check("Europe/Berlin", TZServer)
	if err := a.Users.SetTimezone(ctx, 2, "Asia/Amman"); err != nil {
		t.Fatal(err)
	}
	check("Asia/Amman", TZPersonal)
	if err := a.Users.SetTimezone(ctx, 2, ""); err != nil {
		t.Fatal(err)
	}
	check("Europe/Berlin", TZServer)
}
