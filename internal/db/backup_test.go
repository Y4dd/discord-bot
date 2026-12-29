package db

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBackups(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	conn, err := Open(ctx, filepath.Join(root, "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec(`INSERT INTO jobs (guild_id, type, run_at, payload) VALUES (1, 'marker', 0, '{}')`); err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(root, "backups")
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	first, err := backupIfDue(ctx, conn, dir, start)
	if err != nil || first == "" {
		t.Fatalf("first backup = %q, %v", first, err)
	}
	if again, err := backupIfDue(ctx, conn, dir, start.Add(23*time.Hour)); err != nil || again != "" {
		t.Fatalf("backup before a day passed = %q, %v", again, err)
	}

	// Leftovers from an interrupted backup must not get in the way; the user's files must survive.
	if err := os.WriteFile(filepath.Join(dir, "partial.db"), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	mine := filepath.Join(dir, "bot-before-upgrade.db")
	if err := os.WriteFile(mine, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var last string
	for day := 1; day <= backupsKept+2; day++ {
		if last, err = backupIfDue(ctx, conn, dir, start.AddDate(0, 0, day)); err != nil || last == "" {
			t.Fatalf("day %d backup = %q, %v", day, last, err)
		}
	}
	names, err := listBackups(dir)
	if err != nil || len(names) != backupsKept {
		t.Fatalf("kept %v, %v; want %d backups", names, err, backupsKept)
	}
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Error("oldest backup was not pruned")
	}
	if _, err := os.Stat(mine); err != nil {
		t.Error("a file the bot didn't create was removed")
	}

	restored, err := Open(ctx, last)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var n int
	if err := restored.QueryRow(`SELECT COUNT(*) FROM jobs WHERE type = 'marker'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("restored rows = %d, %v; want 1", n, err)
	}
}
