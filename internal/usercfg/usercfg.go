// Package usercfg stores per-user preferences (currently the personal timezone) that apply in every server.
package usercfg

import (
	"context"
	"database/sql"
	"errors"
	"sync"

	"github.com/disgoorg/snowflake/v2"
)

type Store struct {
	db    *sql.DB
	mu    sync.Mutex
	cache map[snowflake.ID]string
}

func NewStore(db *sql.DB) *Store {
	return &Store{db: db, cache: map[snowflake.ID]string{}}
}

// Timezone returns the user's IANA timezone, or "" if they haven't set one.
func (s *Store) Timezone(ctx context.Context, userID snowflake.ID) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if tz, ok := s.cache[userID]; ok {
		return tz, nil
	}
	var tz string
	err := s.db.QueryRowContext(ctx, `SELECT timezone FROM user_settings WHERE user_id = ?`, int64(userID)).Scan(&tz)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	s.cache[userID] = tz
	return tz, nil
}

// SetTimezone stores the user's timezone; "" clears it.
func (s *Store) SetTimezone(ctx context.Context, userID snowflake.ID, tz string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO user_settings (user_id, timezone) VALUES (?, ?)
		 ON CONFLICT (user_id) DO UPDATE SET timezone = excluded.timezone`, int64(userID), tz); err != nil {
		return err
	}
	s.cache[userID] = tz
	return nil
}
