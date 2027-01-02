package db

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	backupInterval = 24 * time.Hour
	backupsKept    = 7

	backupPrefix = "bot-"
	backupSuffix = ".db"
	backupLayout = "20060102-150405" // UTC; sorts chronologically
)

// RunBackups keeps daily snapshots of the database in a "backups" directory next to dbPath
// until ctx is cancelled. The age of the newest snapshot decides when the next one is due,
// so restarts neither skip nor repeat backups.
func RunBackups(ctx context.Context, conn *sql.DB, dbPath string, logger *slog.Logger) {
	dir := backupDir(dbPath)
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		if path, err := backupIfDue(ctx, conn, dir, time.Now()); err != nil {
			if ctx.Err() == nil {
				logger.Error("database backup failed", slog.Any("err", err))
			}
		} else if path != "" {
			logger.Info("database backed up", slog.String("path", path))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// backupIfDue writes a snapshot unless a recent one exists, then prunes old ones.
// It returns the new snapshot's path, or "" when none was due.
func backupIfDue(ctx context.Context, conn *sql.DB, dir string, now time.Time) (string, error) {
	names, err := listBackups(dir)
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	if len(names) > 0 {
		last, _ := backupTime(names[len(names)-1])
		// A snapshot from the future means the clock was wrong; don't let it block backups.
		if age := now.Sub(last); age >= 0 && age < backupInterval {
			return "", nil
		}
	}

	name := backupPrefix + now.UTC().Format(backupLayout) + backupSuffix
	path := filepath.Join(dir, name)
	if err := snapshot(ctx, conn, dir, name); err != nil {
		return "", err
	}

	names = append(names, name)
	for _, old := range names[:max(0, len(names)-backupsKept)] {
		if err := os.Remove(filepath.Join(dir, old)); err != nil {
			return path, fmt.Errorf("prune: %w", err)
		}
	}
	return path, nil
}

func backupDir(dbPath string) string { return filepath.Join(filepath.Dir(dbPath), "backups") }

// snapshot copies the database to dir/name, replacing what was there.
func snapshot(ctx context.Context, conn *sql.DB, dir, name string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Write under a temporary name so an interrupted backup never looks like a good one.
	tmp := filepath.Join(dir, "partial.db")
	clean := func() error {
		for _, f := range []string{tmp, tmp + "-journal"} {
			if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		return nil
	}
	if err := clean(); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `VACUUM INTO ?`, tmp); err != nil {
		_ = clean() // or it would keep the last free space on a full disk, which the bot itself needs
		return fmt.Errorf("snapshot: %w", err)
	}
	return os.Rename(tmp, filepath.Join(dir, name))
}

// listBackups returns the snapshot file names in dir, oldest first. Other files are ignored,
// so pruning never touches anything the bot didn't create.
func listBackups(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if _, ok := backupTime(e.Name()); ok && e.Type().IsRegular() {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	return names, nil
}

func backupTime(name string) (time.Time, bool) {
	s, ok := strings.CutPrefix(name, backupPrefix)
	if !ok {
		return time.Time{}, false
	}
	if s, ok = strings.CutSuffix(s, backupSuffix); !ok {
		return time.Time{}, false
	}
	t, err := time.Parse(backupLayout, s)
	return t, err == nil
}
