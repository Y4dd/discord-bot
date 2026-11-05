package moderation

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/amjadw/discord-bot/internal/db"
)

func TestCaseStore(t *testing.T) {
	ctx := context.Background()
	conn, err := db.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	s := &CaseStore{db: conn}

	mk := func(guild, target int64, a Action) *Case {
		c := &Case{GuildID: snow(guild), TargetID: snow(target), ModeratorID: 1, Action: a, Reason: "r"}
		if err := s.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	w1 := mk(10, 100, ActionWarn)
	mk(10, 100, ActionWarn)
	mk(10, 100, ActionKick)
	other := mk(20, 100, ActionWarn)

	if w1.CaseNo != 1 || other.CaseNo != 1 {
		t.Fatalf("case numbers must be per guild: got %d and %d", w1.CaseNo, other.CaseNo)
	}
	if n, _ := s.ActiveWarnings(ctx, 10, 100); n != 2 {
		t.Fatalf("active warnings = %d, want 2", n)
	}
	if _, err := s.RevokeWarning(ctx, 10, 3); err == nil {
		t.Fatal("revoking a kick case should fail")
	}
	if _, err := s.RevokeWarning(ctx, 10, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RevokeWarning(ctx, 10, 1); err == nil {
		t.Fatal("double revoke should fail")
	}
	if n, _ := s.ActiveWarnings(ctx, 10, 100); n != 1 {
		t.Fatalf("active warnings after revoke = %d, want 1", n)
	}
	if n, _ := s.ClearWarnings(ctx, 10, 100); n != 1 {
		t.Fatalf("cleared = %d, want 1", n)
	}
	history, err := s.ForTarget(ctx, 10, 100, 10)
	if err != nil || len(history) != 3 || history[0].CaseNo != 3 {
		t.Fatalf("history = %+v, %v", history, err)
	}
	if err := s.UpdateReason(ctx, 10, 99, "x"); err == nil {
		t.Fatal("updating missing case should fail")
	}
}
