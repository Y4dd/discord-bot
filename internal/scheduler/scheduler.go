// Package scheduler is a small persistent job queue backed by SQLite.
//
// Jobs survive restarts: anything that must happen "later" (temp-ban expiry, reminders,
// event occurrences, giveaway endings, ...) is stored as a row and executed by the poll loop.
package scheduler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/disgoorg/snowflake/v2"
)

// maxAttempts spreads retries over about 4 hours, so a Discord outage doesn't turn a temporary ban into
// a permanent one or end a recurring event.
const maxAttempts = 10

type Job struct {
	ID       int64
	GuildID  snowflake.ID
	Type     string
	Key      string
	RunAt    time.Time
	Payload  json.RawMessage
	Attempts int
}

// Decode unmarshals the job payload into v.
func (j Job) Decode(v any) error { return json.Unmarshal(j.Payload, v) }

// HandlerFunc executes a job. Returning an error retries the job with backoff
// (up to maxAttempts); return nil for permanent failures you don't want retried.
type HandlerFunc func(ctx context.Context, job Job) error

type Scheduler struct {
	db       *sql.DB
	logger   *slog.Logger
	interval time.Duration
	now      func() time.Time

	mu       sync.RWMutex
	handlers map[string]HandlerFunc
	wake     chan struct{}
}

func New(db *sql.DB, logger *slog.Logger) *Scheduler {
	return &Scheduler{
		db:       db,
		logger:   logger.With(slog.String("component", "scheduler")),
		interval: 2 * time.Second,
		now:      time.Now,
		handlers: map[string]HandlerFunc{},
		wake:     make(chan struct{}, 1),
	}
}

// Handle registers the handler for a job type.
func (s *Scheduler) Handle(jobType string, h HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.handlers[jobType]; ok {
		panic("scheduler: duplicate handler for " + jobType)
	}
	s.handlers[jobType] = h
}

type ScheduleOpts struct {
	GuildID snowflake.ID
	// Key, when set, replaces any existing pending job with the same key.
	Key string
}

// Schedule enqueues a job of jobType to run at runAt with the JSON-encoded payload.
func (s *Scheduler) Schedule(ctx context.Context, jobType string, runAt time.Time, payload any, opts ScheduleOpts) (int64, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return 0, fmt.Errorf("encode payload: %w", err)
	}
	var key sql.NullString
	if opts.Key != "" {
		key = sql.NullString{String: opts.Key, Valid: true}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if key.Valid {
		// A running job may reschedule itself under its own key: detach the key from it first.
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET key = NULL WHERE key = ? AND status = 'running'`, key); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM jobs WHERE key = ?`, key); err != nil {
			return 0, err
		}
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO jobs (guild_id, type, key, run_at, payload) VALUES (?, ?, ?, ?, ?)`,
		int64(opts.GuildID), jobType, key, runAt.Unix(), string(data))
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	s.poke()
	return id, nil
}

// Cancel removes a pending job by id.
func (s *Scheduler) Cancel(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM jobs WHERE id = ? AND status = 'pending'`, id)
	return err
}

// CancelKey removes the job with the given key, if any, unless it is running. Returns whether a job was removed.
func (s *Scheduler) CancelKey(ctx context.Context, key string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM jobs WHERE key = ? AND status != 'running'`, key)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// CancelPrefix removes all pending jobs whose key starts with prefix.
func (s *Scheduler) CancelPrefix(ctx context.Context, prefix string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM jobs WHERE key LIKE ? ESCAPE '\' AND status = 'pending'`, escapeLike(prefix)+"%")
	return err
}

// Pending lists pending jobs of a type for a guild (used e.g. for /remind list).
func (s *Scheduler) Pending(ctx context.Context, guildID snowflake.ID, jobType string, keyPrefix string) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, guild_id, type, COALESCE(key, ''), run_at, payload, attempts FROM jobs
		 WHERE status = 'pending' AND guild_id = ? AND type = ? AND COALESCE(key, '') LIKE ? ESCAPE '\'
		 ORDER BY run_at`, int64(guildID), jobType, escapeLike(keyPrefix)+"%")
	if err != nil {
		return nil, err
	}
	return scanJobs(rows)
}

// Recover gives jobs left "running" by a crash, and jobs that were given up on (Discord was down for hours, say),
// a new round of attempts, unless a newer job has their key. So handlers must cope with running days late.
func (s *Scheduler) Recover(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE OR IGNORE jobs SET status = 'pending', attempts = 0 WHERE status IN ('running', 'failed')`)
	return err
}

// Run executes due jobs until ctx is cancelled. It returns once the jobs it has started are done.
func (s *Scheduler) Run(ctx context.Context) {
	if err := s.Recover(ctx); err != nil {
		s.logger.Error("recover jobs", slog.Any("err", err))
	}
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		s.RunDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.wake:
		}
	}
}

// RunDue executes all currently due jobs once. Exported for tests.
func (s *Scheduler) RunDue(ctx context.Context) {
	for {
		jobs, err := s.claimDue(ctx, 25)
		if err != nil {
			if ctx.Err() == nil {
				s.logger.Error("claim due jobs", slog.Any("err", err))
			}
			return
		}
		if len(jobs) == 0 {
			return
		}
		var wg sync.WaitGroup
		for _, job := range jobs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.execute(ctx, job)
			}()
		}
		wg.Wait()
	}
}

func (s *Scheduler) claimDue(ctx context.Context, limit int) ([]Job, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx,
		`SELECT id, guild_id, type, COALESCE(key, ''), run_at, payload, attempts FROM jobs
		 WHERE status = 'pending' AND run_at <= ? ORDER BY run_at LIMIT ?`, s.now().Unix(), limit)
	if err != nil {
		return nil, err
	}
	jobs, err := scanJobs(rows)
	if err != nil {
		return nil, err
	}
	for _, j := range jobs {
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET status = 'running' WHERE id = ?`, j.ID); err != nil {
			return nil, err
		}
	}
	return jobs, tx.Commit()
}

func (s *Scheduler) execute(ctx context.Context, job Job) {
	s.mu.RLock()
	h, ok := s.handlers[job.Type]
	s.mu.RUnlock()

	logger := s.logger.With(slog.Int64("job_id", job.ID), slog.String("type", job.Type))
	var err error
	if !ok {
		err = errors.New("no handler registered")
	} else {
		// Not cancelled at shutdown: a job stopped halfway can repeat a message after the restart, or never send it.
		jobCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		err = safeCall(jobCtx, h, job)
		cancel()
	}
	if err == nil {
		if _, dbErr := s.db.ExecContext(context.WithoutCancel(ctx), `DELETE FROM jobs WHERE id = ?`, job.ID); dbErr != nil {
			logger.Error("delete finished job", slog.Any("err", dbErr))
		}
		return
	}

	attempts := job.Attempts + 1
	if attempts >= maxAttempts || !ok {
		logger.Error("job failed permanently", slog.Any("err", err), slog.Int("attempts", attempts))
		_, _ = s.db.ExecContext(context.WithoutCancel(ctx),
			`UPDATE jobs SET status = 'failed', attempts = ?, last_error = ? WHERE id = ?`, attempts, err.Error(), job.ID)
		return
	}
	backoff := time.Duration(1<<attempts) * 15 * time.Second
	logger.Warn("job failed, retrying", slog.Any("err", err), slog.Duration("in", backoff))
	_, _ = s.db.ExecContext(context.WithoutCancel(ctx),
		`UPDATE jobs SET status = 'pending', attempts = ?, last_error = ?, run_at = ? WHERE id = ?`,
		attempts, err.Error(), s.now().Add(backoff).Unix(), job.ID)
}

func safeCall(ctx context.Context, h HandlerFunc, job Job) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return h(ctx, job)
}

func (s *Scheduler) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func scanJobs(rows *sql.Rows) ([]Job, error) {
	defer rows.Close()
	var jobs []Job
	for rows.Next() {
		var (
			j       Job
			guildID int64
			runAt   int64
			payload string
		)
		if err := rows.Scan(&j.ID, &guildID, &j.Type, &j.Key, &runAt, &payload, &j.Attempts); err != nil {
			return nil, err
		}
		j.GuildID = snowflake.ID(guildID)
		j.RunAt = time.Unix(runAt, 0)
		j.Payload = json.RawMessage(payload)
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

func escapeLike(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '%', '_', '\\':
			out = append(out, '\\')
		}
		out = append(out, s[i])
	}
	return string(out)
}
