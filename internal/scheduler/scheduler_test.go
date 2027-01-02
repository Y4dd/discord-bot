package scheduler

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Y4dd/jester/internal/db"
)

func newTestScheduler(t *testing.T) *Scheduler {
	t.Helper()
	conn, err := db.Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return New(conn, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestRunsDueJobsOnly(t *testing.T) {
	s := newTestScheduler(t)
	ctx := context.Background()
	now := time.Unix(1_000_000, 0)
	s.now = func() time.Time { return now }

	var got []string
	s.Handle("echo", func(_ context.Context, j Job) error {
		var p struct{ Msg string }
		if err := j.Decode(&p); err != nil {
			return err
		}
		got = append(got, p.Msg)
		return nil
	})
	if _, err := s.Schedule(ctx, "echo", now.Add(-time.Second), map[string]string{"Msg": "due"}, ScheduleOpts{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Schedule(ctx, "echo", now.Add(time.Hour), map[string]string{"Msg": "later"}, ScheduleOpts{}); err != nil {
		t.Fatal(err)
	}
	s.RunDue(ctx)
	if len(got) != 1 || got[0] != "due" {
		t.Fatalf("got %v, want [due]", got)
	}
	now = now.Add(2 * time.Hour)
	s.RunDue(ctx)
	if len(got) != 2 || got[1] != "later" {
		t.Fatalf("got %v, want [due later]", got)
	}
	// Finished jobs are deleted, so nothing runs again.
	s.RunDue(ctx)
	if len(got) != 2 {
		t.Fatalf("job re-ran: %v", got)
	}
}

func TestKeyReplacesAndCancels(t *testing.T) {
	s := newTestScheduler(t)
	ctx := context.Background()
	var runs atomic.Int32
	s.Handle("k", func(context.Context, Job) error { runs.Add(1); return nil })

	past := time.Now().Add(-time.Minute)
	for range 3 {
		if _, err := s.Schedule(ctx, "k", past, nil, ScheduleOpts{Key: "same"}); err != nil {
			t.Fatal(err)
		}
	}
	s.RunDue(ctx)
	if runs.Load() != 1 {
		t.Fatalf("keyed job ran %d times, want 1", runs.Load())
	}

	if _, err := s.Schedule(ctx, "k", past, nil, ScheduleOpts{Key: "gone"}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.CancelKey(ctx, "gone"); err != nil || !ok {
		t.Fatalf("CancelKey = %v, %v", ok, err)
	}
	s.RunDue(ctx)
	if runs.Load() != 1 {
		t.Fatalf("cancelled job ran")
	}
}

func TestJobCanRescheduleItselfWithSameKey(t *testing.T) {
	s := newTestScheduler(t)
	ctx := context.Background()
	var runs int
	s.Handle("recur", func(ctx context.Context, j Job) error {
		runs++
		_, err := s.Schedule(ctx, "recur", time.Now().Add(time.Hour), nil, ScheduleOpts{Key: j.Key})
		return err
	})
	if _, err := s.Schedule(ctx, "recur", time.Now().Add(-time.Second), nil, ScheduleOpts{Key: "series:1"}); err != nil {
		t.Fatal(err)
	}
	s.RunDue(ctx)
	if runs != 1 {
		t.Fatalf("runs = %d", runs)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM jobs WHERE key = 'series:1' AND status = 'pending'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("pending keyed jobs = %d, %v", n, err)
	}
}

func TestRetryWithBackoffThenFail(t *testing.T) {
	s := newTestScheduler(t)
	ctx := context.Background()
	now := time.Unix(2_000_000, 0)
	s.now = func() time.Time { return now }
	var runs int
	s.Handle("flaky", func(context.Context, Job) error { runs++; return errors.New("boom") })
	if _, err := s.Schedule(ctx, "flaky", now, nil, ScheduleOpts{}); err != nil {
		t.Fatal(err)
	}
	for range maxAttempts {
		s.RunDue(ctx)
		now = now.Add(24 * time.Hour)
	}
	s.RunDue(ctx)
	if runs != maxAttempts {
		t.Fatalf("runs = %d, want %d", runs, maxAttempts)
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM jobs`).Scan(&status); err != nil || status != "failed" {
		t.Fatalf("status = %q, %v", status, err)
	}
}

func TestRecoversFailedJobs(t *testing.T) {
	s := newTestScheduler(t)
	ran := make(chan string, 10)
	s.Handle("x", func(_ context.Context, j Job) error { ran <- string(j.Payload); return nil })
	if _, err := s.db.Exec(`INSERT INTO jobs (type, key, run_at, payload, status, attempts) VALUES
		('x', 'a', 0, '"given up"', 'failed', 10), ('x', 'b', 0, '"replaced"', 'failed', 10), ('x', 'b', 0, '"newer"', 'pending', 0)`); err != nil {
		t.Fatal(err)
	}
	if err := s.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.RunDue(t.Context())
	close(ran)
	got := map[string]bool{}
	for p := range ran {
		got[p] = true
	}
	if len(got) != 2 || !got[`"given up"`] || !got[`"newer"`] {
		t.Fatalf("ran %v, want the given up and the newer job", got)
	}
}

func TestRecoversRunningJobsOnStart(t *testing.T) {
	s := newTestScheduler(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.Handle("x", func(context.Context, Job) error { close(done); return nil })
	if _, err := s.db.Exec(`INSERT INTO jobs (type, run_at, status) VALUES ('x', 0, 'running')`); err != nil {
		t.Fatal(err)
	}
	go s.Run(ctx)
	defer cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stuck running job was not recovered")
	}
}

// A giveaway saves its winners before it announces them, so stopping in between would lose the announcement.
func TestShutdownLetsStartedJobsFinish(t *testing.T) {
	s := newTestScheduler(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	var jobErr error
	finished := false
	s.Handle("x", func(jobCtx context.Context, _ Job) error {
		stop()
		time.Sleep(50 * time.Millisecond)
		jobErr = jobCtx.Err()
		finished = true
		return jobErr
	})
	if _, err := s.Schedule(ctx, "x", time.Now(), nil, ScheduleOpts{}); err != nil {
		t.Fatal(err)
	}
	s.Run(ctx)
	if !finished || jobErr != nil {
		t.Fatalf("job finished = %v, its context: %v", finished, jobErr)
	}
	var left int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM jobs`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d jobs left to repeat, %v", left, err)
	}
}
