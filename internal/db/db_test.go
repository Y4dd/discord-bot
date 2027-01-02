package db

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
)

// Transactions that read before they write must wait for each other instead of failing with SQLITE_BUSY.
func TestConcurrentTransactions(t *testing.T) {
	ctx := context.Background()
	conn, err := Open(ctx, filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	bump := func() error {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback() //nolint:errcheck // no-op after Commit
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM jobs`).Scan(&n); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO jobs (guild_id, type, run_at, payload) VALUES (1, 'x', ?, '{}')`, n); err != nil {
			return err
		}
		return tx.Commit()
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				if err := bump(); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	var n int
	if err := conn.QueryRow(`SELECT COUNT(DISTINCT run_at) FROM jobs`).Scan(&n); err != nil || n != 160 {
		t.Errorf("distinct counts = %d, %v; want 160", n, err)
	}
}
