package moderation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/disgoorg/snowflake/v2"
)

type Action string

const (
	ActionWarn      Action = "warn"
	ActionKick      Action = "kick"
	ActionBan       Action = "ban"
	ActionTempBan   Action = "tempban"
	ActionUnban     Action = "unban"
	ActionTimeout   Action = "timeout"
	ActionUntimeout Action = "untimeout"
	ActionPurge     Action = "purge"
	ActionLock      Action = "lock"
	ActionUnlock    Action = "unlock"
)

type Case struct {
	ID          int64
	GuildID     snowflake.ID
	CaseNo      int
	Action      Action
	TargetID    snowflake.ID
	ModeratorID snowflake.ID
	Reason      string
	Duration    time.Duration
	Active      bool // false for a warning that was revoked or has expired
	CreatedAt   time.Time
	ExpiresAt   time.Time // only used by Create. Zero: never
}

// OnChannel reports whether TargetID is a channel rather than a user.
func (c *Case) OnChannel() bool {
	return c.Action == ActionLock || c.Action == ActionUnlock || c.Action == ActionPurge
}

type CaseStore struct{ db *sql.DB }

func NewCaseStore(db *sql.DB) *CaseStore { return &CaseStore{db: db} }

func (s *CaseStore) Create(ctx context.Context, c *Case) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(case_no), 0) + 1 FROM mod_cases WHERE guild_id = ?`, int64(c.GuildID)).Scan(&c.CaseNo); err != nil {
		return err
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now()
	}
	var dur sql.NullInt64
	if c.Duration > 0 {
		dur = sql.NullInt64{Int64: int64(c.Duration.Seconds()), Valid: true}
	}
	var expires sql.NullInt64
	if !c.ExpiresAt.IsZero() {
		expires = sql.NullInt64{Int64: c.ExpiresAt.Unix(), Valid: true}
	}
	c.Active = true
	res, err := tx.ExecContext(ctx,
		`INSERT INTO mod_cases (guild_id, case_no, action, target_id, moderator_id, reason, duration_s, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		int64(c.GuildID), c.CaseNo, string(c.Action), int64(c.TargetID), int64(c.ModeratorID), c.Reason, dur, c.CreatedAt.Unix(), expires)
	if err != nil {
		return err
	}
	c.ID, _ = res.LastInsertId()
	return tx.Commit()
}

func (s *CaseStore) Get(ctx context.Context, guildID snowflake.ID, caseNo int) (*Case, error) {
	rows, err := s.db.QueryContext(ctx, caseSelect+` WHERE guild_id = ? AND case_no = ?`, int64(guildID), caseNo)
	if err != nil {
		return nil, err
	}
	cases, err := scanCases(rows)
	if err != nil {
		return nil, err
	}
	if len(cases) == 0 {
		return nil, nil
	}
	return &cases[0], nil
}

// ForTarget lists the most recent cases against a user.
func (s *CaseStore) ForTarget(ctx context.Context, guildID, targetID snowflake.ID, limit int) ([]Case, error) {
	rows, err := s.db.QueryContext(ctx, caseSelect+` WHERE guild_id = ? AND target_id = ? ORDER BY case_no DESC LIMIT ?`,
		int64(guildID), int64(targetID), limit)
	if err != nil {
		return nil, err
	}
	return scanCases(rows)
}

// CaseFilter narrows List. Zero values match everything.
type CaseFilter struct {
	TargetID      snowflake.ID
	Action        Action
	Limit, Offset int
}

// List returns a page of the guild's cases, newest first, and how many match in total.
func (s *CaseStore) List(ctx context.Context, guildID snowflake.ID, f CaseFilter) ([]Case, int, error) {
	const where = ` WHERE guild_id = ?1 AND (?2 = 0 OR target_id = ?2) AND (?3 = '' OR action = ?3)`
	args := []any{int64(guildID), int64(f.TargetID), string(f.Action)}
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM mod_cases`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, caseSelect+where+` ORDER BY case_no DESC LIMIT ?4 OFFSET ?5`, append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	cases, err := scanCases(rows)
	return cases, total, err
}

// LastBan returns the latest ban, temporary ban or unban of a user, or "" if there is none.
func (s *CaseStore) LastBan(ctx context.Context, guildID, targetID snowflake.ID) (Action, error) {
	var a Action
	err := s.db.QueryRowContext(ctx, `SELECT action FROM mod_cases WHERE guild_id = ? AND target_id = ? AND action IN (?, ?, ?)
		ORDER BY case_no DESC LIMIT 1`, int64(guildID), int64(targetID), ActionBan, ActionTempBan, ActionUnban).Scan(&a)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return a, err
}

func (s *CaseStore) ActiveWarnings(ctx context.Context, guildID, targetID snowflake.ID) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM mod_cases WHERE guild_id = ? AND target_id = ? AND action = 'warn' AND `+isActive,
		int64(guildID), int64(targetID)).Scan(&n)
	return n, err
}

// RevokeWarning deactivates a warning case. Returns an error if the case isn't an active warning.
func (s *CaseStore) RevokeWarning(ctx context.Context, guildID snowflake.ID, caseNo int) (*Case, error) {
	c, err := s.Get(ctx, guildID, caseNo)
	if err != nil {
		return nil, err
	}
	if c == nil || c.Action != ActionWarn {
		return nil, errors.New("not a warning")
	}
	if !c.Active {
		return nil, errors.New("already revoked or expired")
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE mod_cases SET active = 0 WHERE id = ?`, c.ID); err != nil {
		return nil, err
	}
	c.Active = false
	return c, nil
}

// ClearWarnings revokes all active warnings for a user and returns how many were cleared.
func (s *CaseStore) ClearWarnings(ctx context.Context, guildID, targetID snowflake.ID) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE mod_cases SET active = 0 WHERE guild_id = ? AND target_id = ? AND action = 'warn' AND `+isActive,
		int64(guildID), int64(targetID))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *CaseStore) UpdateReason(ctx context.Context, guildID snowflake.ID, caseNo int, reason string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE mod_cases SET reason = ? WHERE guild_id = ? AND case_no = ?`, reason, int64(guildID), caseNo)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("case #%d not found", caseNo)
	}
	return nil
}

const isActive = `(active AND COALESCE(expires_at > unixepoch(), 1))`

const caseSelect = `SELECT id, guild_id, case_no, action, target_id, moderator_id, reason, COALESCE(duration_s, 0), ` + isActive + `, created_at FROM mod_cases`

func scanCases(rows *sql.Rows) ([]Case, error) {
	defer rows.Close()
	var out []Case
	for rows.Next() {
		var (
			c                       Case
			guild, target, mod, dur int64
			created                 int64
			action                  string
		)
		if err := rows.Scan(&c.ID, &guild, &c.CaseNo, &action, &target, &mod, &c.Reason, &dur, &c.Active, &created); err != nil {
			return nil, err
		}
		c.GuildID, c.TargetID, c.ModeratorID = snowflake.ID(guild), snowflake.ID(target), snowflake.ID(mod)
		c.Action = Action(action)
		c.Duration = time.Duration(dur) * time.Second
		c.CreatedAt = time.Unix(created, 0)
		out = append(out, c)
	}
	return out, rows.Err()
}
