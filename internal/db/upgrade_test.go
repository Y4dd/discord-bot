package db

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
)

// An existing database is copied before its layout changes. A new one, or one that is up to date, is not.
func TestBackupBeforeUpgrade(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bot.db")
	old, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, old, mustSub(migrations, "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 14); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`INSERT INTO jobs (guild_id, type, run_at, payload) VALUES (1, 'marker', 0, '{}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`INSERT INTO birthdays (guild_id, user_id, month, day) VALUES (1, 7, 1, 4); INSERT INTO birthday_runs VALUES (1, '2027-01-04');
		INSERT INTO event_series (guild_id, name, ping_role_id, duration_s, tz, dtstart, next_start, creator_id, created_at, slot) VALUES (1, 'all', 1, 1, '', 1, 1, 1, 1, 1), (1, 'some', 5, 1, '', 1, 1, 1, 1, 1);
		INSERT INTO giveaways (id, guild_id, channel_id, prize, winners, host_id, ends_at, status, winner_ids) VALUES (1, 1, 1, 'x', 2, 1, 1, 'ended', '20,31');
		INSERT INTO giveaway_entries VALUES (1, 2), (1, 20), (1, 3), (1, 31)`); err != nil {
		t.Fatal(err)
	}
	old.Close()

	copied := filepath.Join(backupDir(path), "before-upgrade-from-14.db")
	for range 2 { // the second time it is up to date
		conn, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		var date string // who was congratulated today isn't again after the upgrade
		if err := conn.QueryRow(`SELECT date FROM birthday_greetings WHERE guild_id = 1 AND user_id = 7`).Scan(&date); err != nil || date != "2027-01-04" {
			t.Errorf("congratulated on %q, %v", date, err)
		}
		var pings string // @everyone didn't ping anyone before, and must not start to
		if err := conn.QueryRow(`SELECT GROUP_CONCAT(name || ping_role_id) FROM event_series`).Scan(&pings); err != nil || pings != "all0,some5" {
			t.Errorf("events ping %q, %v", pings, err)
		}
		var drawn string // winners from before the upgrade don't win a reroll
		if err := conn.QueryRow(`SELECT GROUP_CONCAT(user_id) FROM giveaway_entries WHERE drawn`).Scan(&drawn); err != nil || drawn != "20,31" {
			t.Errorf("already drawn: %q, %v", drawn, err)
		}
		conn.Close()
		if files, err := os.ReadDir(backupDir(path)); err != nil || len(files) != 1 {
			t.Fatalf("backups: %v, %v", files, err)
		}
	}
	before, err := sql.Open("sqlite", "file:"+copied)
	if err != nil {
		t.Fatal(err)
	}
	defer before.Close()
	var jobs, newTables int
	if err := before.QueryRow(`SELECT (SELECT COUNT(*) FROM jobs), (SELECT COUNT(*) FROM sqlite_master WHERE name = 'saved_queues')`).Scan(&jobs, &newTables); err != nil || jobs != 1 || newTables != 0 {
		t.Errorf("copy has %d jobs and %d new tables, %v", jobs, newTables, err)
	}

	fresh := filepath.Join(t.TempDir(), "bot.db")
	conn, err := Open(ctx, fresh)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if _, err := os.Stat(backupDir(fresh)); !os.IsNotExist(err) {
		t.Errorf("a new database was backed up: %v", err)
	}
}
