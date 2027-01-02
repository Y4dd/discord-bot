package web

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/modules/moderation"
)

type caseJSON struct {
	No        int               `json:"no"`
	Action    moderation.Action `json:"action"`
	Target    person            `json:"target"`
	Moderator person            `json:"moderator"`
	Reason    string            `json:"reason"`
	Duration  int64             `json:"duration"` // seconds
	Active    bool              `json:"active"`
	CreatedAt time.Time         `json:"created_at"`
}

func (s *Server) caseList(ctx context.Context, guildID snowflake.ID, f moderation.CaseFilter) ([]caseJSON, int, error) {
	list, total, err := s.cases.List(ctx, guildID, f)
	if err != nil {
		return nil, 0, err
	}
	var ids []snowflake.ID
	for _, c := range list {
		ids = append(ids, c.ModeratorID)
		if !c.OnChannel() {
			ids = append(ids, c.TargetID)
		}
	}
	people := s.people(ctx, guildID, ids...)
	out := make([]caseJSON, len(list))
	for i, c := range list {
		target := people[c.TargetID]
		if c.OnChannel() {
			target = person{ID: c.TargetID, Name: "#" + s.channelName(c.TargetID)}
		}
		out[i] = caseJSON{c.CaseNo, c.Action, target, people[c.ModeratorID], c.Reason,
			int64(c.Duration.Seconds()), c.Active, c.CreatedAt}
	}
	return out, total, nil
}

func (s *Server) listCases(r *request) (any, error) {
	q := r.URL.Query()
	f := moderation.CaseFilter{Action: moderation.Action(q.Get("action")), Limit: pageSize, Offset: (r.page() - 1) * pageSize}
	if v := strings.TrimSpace(q.Get("user")); v != "" {
		id, err := snowflake.Parse(v)
		if err != nil {
			return nil, app.Errorf("Enter a numeric Discord user ID.")
		}
		f.TargetID = id
	}
	cases, total, err := s.caseList(r.Context(), r.guildID, f)
	if err != nil {
		return nil, err
	}
	return map[string]any{"cases": cases, "total": total, "page_size": pageSize}, nil
}

func (s *Server) editCase(r *request) (any, error) {
	no, err := r.pathInt("no")
	if err != nil {
		return nil, err
	}
	var in struct {
		Reason string `json:"reason"`
	}
	if err := r.decode(&in); err != nil {
		return nil, err
	}
	in.Reason = strings.TrimSpace(in.Reason)
	if n := len([]rune(in.Reason)); n < 1 || n > 400 {
		return nil, app.Errorf("The reason must be 1-400 characters.")
	}
	if err := s.cases.UpdateReason(r.Context(), r.guildID, int(no), in.Reason); err != nil {
		return nil, app.Errorf("%v", err)
	}
	s.audit(r, "case reason changed", slog.Int64("case", no))
	return message{fmt.Sprintf("Updated case #%d", no)}, nil
}

func (s *Server) revokeCase(r *request) (any, error) {
	no, err := r.pathInt("no")
	if err != nil {
		return nil, err
	}
	if _, err := s.cases.RevokeWarning(r.Context(), r.guildID, int(no)); err != nil {
		return nil, app.Errorf("Case #%d can't be revoked: %v.", no, err)
	}
	s.audit(r, "warning revoked", slog.Int64("case", no))
	return message{fmt.Sprintf("Revoked warning #%d", no)}, nil
}

// audit logs who changed something from the dashboard.
func (s *Server) audit(r *request, what string, attrs ...any) {
	s.logger.Info(what, append(attrs, slog.String("guild", r.guildID.String()), slog.String("user", r.member.User.ID.String()))...)
}
