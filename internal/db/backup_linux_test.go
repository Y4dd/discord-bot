package db

import (
	"context"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestFailedBackupLeavesNothing(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "bot.db")
	conn, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 3000)
		INSERT INTO jobs (guild_id, type, run_at, payload) SELECT 1, 'marker', 0, hex(randomblob(500)) FROM n`); err != nil {
		t.Fatal(err)
	}
	// A limit on file size stands in for a disk that is full halfway through.
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	signal.Ignore(syscall.SIGXFSZ)
	small := limit
	small.Cur = 1 << 20
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &small); err != nil {
		t.Fatal(err)
	}
	_, err = backupIfDue(ctx, conn, backupDir(path), time.Now())
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	if err == nil {
		t.Fatal("the backup fitted, so this tests nothing")
	}
	files, err := os.ReadDir(backupDir(path))
	if err != nil || len(files) != 0 {
		t.Errorf("a failed backup left %v, %v", files, err)
	}
	if again, err := backupIfDue(ctx, conn, backupDir(path), time.Now()); err != nil || again == "" {
		t.Errorf("backup once there is space = %q, %v", again, err)
	}
}
