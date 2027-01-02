// Package db opens the SQLite database and applies embedded migrations.
package db

import (
	"context"
	"database/sql"
	"embed"
	"fmt"

	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Open opens (creating if needed) the SQLite database at path and runs all pending migrations.
func Open(ctx context.Context, path string) (*sql.DB, error) {
	// _txlock: transactions here read before they write. Started as plain readers they fail at once, without
	// waiting for busy_timeout, if someone else writes in between.
	dsn := fmt.Sprintf("file:%s?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)", path)
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// SQLite allows one writer at a time; a small pool plus busy_timeout keeps contention manageable.
	conn.SetMaxOpenConns(4)
	if err := conn.PingContext(ctx); err != nil {
		conn.Close()
		return nil, err
	}
	if err := migrate(ctx, conn, path); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

// migrate applies pending migrations. Before changing an existing database it keeps a copy, so a bad upgrade can be undone.
func migrate(ctx context.Context, conn *sql.DB, path string) error {
	provider, err := goose.NewProvider(goose.DialectSQLite3, conn, mustSub(migrations, "migrations"))
	if err != nil {
		return fmt.Errorf("goose provider: %w", err)
	}
	current, target, err := provider.GetVersions(ctx)
	if err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if current > 0 && current < target {
		// Named after the version, so a bot that keeps restarting on a failing upgrade doesn't push out the daily backups.
		if err := snapshot(ctx, conn, backupDir(path), fmt.Sprintf("before-upgrade-from-%d.db", current)); err != nil {
			return fmt.Errorf("back up before upgrading: %w", err)
		}
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	return nil
}
