package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

const (
	sessionCookie = "session"
	stateCookie   = "oauth_state"
	sessionLife   = 30 * 24 * time.Hour

	// How long a member's roles are trusted before asking Discord again.
	memberLife = 30 * time.Second
)

func (s *Server) redirectURI() string {
	return strings.TrimSuffix(s.app.Config.WebURL, "/") + "/auth/callback"
}

func (s *Server) cookie(name, value, path string, life time.Duration) *http.Cookie {
	c := &http.Cookie{Name: name, Value: value, Path: path, MaxAge: int(life.Seconds()),
		HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteLaxMode}
	if value == "" {
		c.MaxAge = -1
	}
	return c
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	state := rand.Text()
	http.SetCookie(w, s.cookie(stateCookie, state, "/auth", 10*time.Minute))
	q := url.Values{
		"client_id": {s.app.Client.ApplicationID.String()}, "response_type": {"code"}, "scope": {"identify"},
		"redirect_uri": {s.redirectURI()}, "state": {state}, "prompt": {"none"},
	}
	http.Redirect(w, r, "https://discord.com/oauth2/authorize?"+q.Encode(), http.StatusFound)
}

func (s *Server) callback(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, s.cookie(stateCookie, "", "/auth", 0))
	back := func(reason string) { http.Redirect(w, r, "/?login="+reason, http.StatusFound) }

	state, err := r.Cookie(stateCookie)
	if err != nil || state.Value == "" || subtle.ConstantTimeCompare([]byte(state.Value), []byte(r.URL.Query().Get("state"))) != 1 {
		back("expired")
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		back("cancelled")
		return
	}
	token, err := s.app.Client.Rest.GetAccessToken(s.app.Client.ApplicationID, s.app.Config.DiscordClientSecret,
		code, s.redirectURI(), rest.WithCtx(r.Context()))
	if err != nil {
		s.logger.Error("exchange login code (check DISCORD_CLIENT_SECRET and WEB_URL)", slog.Any("err", err))
		back("failed")
		return
	}
	user, err := s.app.Client.Rest.GetCurrentUser(token.AccessToken, rest.WithCtx(r.Context()))
	if err != nil {
		s.logger.Error("fetch signed-in user", slog.Any("err", err))
		back("failed")
		return
	}
	if !s.allowed(user.ID) {
		s.logger.Warn("login refused: not in WEB_ALLOWED_USERS", slog.String("user", user.ID.String()))
		back("denied")
		return
	}
	cookie, err := s.NewSession(r.Context(), user.ID)
	if err != nil {
		s.logger.Error("create session", slog.Any("err", err))
		back("failed")
		return
	}
	http.SetCookie(w, cookie)
	http.Redirect(w, r, "/", http.StatusFound)
}

// NewSession signs userID in and returns the cookie that proves it.
func (s *Server) NewSession(ctx context.Context, userID snowflake.ID) (*http.Cookie, error) {
	token := rand.Text()
	now := time.Now()
	if _, err := s.app.DB.ExecContext(ctx, `DELETE FROM web_sessions WHERE expires_at <= ?`, now.Unix()); err != nil {
		return nil, err
	}
	if _, err := s.app.DB.ExecContext(ctx, `INSERT INTO web_sessions (token_hash, user_id, expires_at) VALUES (?, ?, ?)`,
		hashToken(token), int64(userID), now.Add(sessionLife).Unix()); err != nil {
		return nil, err
	}
	return s.cookie(sessionCookie, token, "/", sessionLife), nil
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		if _, err := s.app.DB.ExecContext(r.Context(), `DELETE FROM web_sessions WHERE token_hash = ?`, hashToken(c.Value)); err != nil {
			s.fail(w, &request{Request: r}, err)
			return
		}
	}
	http.SetCookie(w, s.cookie(sessionCookie, "", "/", 0))
	writeJSON(w, http.StatusOK, nil)
}

// session returns the signed-in user, if any.
func (s *Server) session(r *http.Request) (snowflake.ID, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return 0, false
	}
	var userID int64
	if err := s.app.DB.QueryRowContext(r.Context(), `SELECT user_id FROM web_sessions WHERE token_hash = ? AND expires_at > ?`,
		hashToken(c.Value), time.Now().Unix()).Scan(&userID); err != nil {
		return 0, false
	}
	id := snowflake.ID(userID)
	return id, s.allowed(id)
}

func (s *Server) allowed(id snowflake.ID) bool {
	list := s.app.Config.WebAllowedUsers
	return len(list) == 0 || slices.Contains(list, id)
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

type guildInfo struct {
	ID          snowflake.ID `json:"id"`
	Name        string       `json:"name"`
	Icon        *string      `json:"icon"`
	Members     int          `json:"members"`
	CanManage   bool         `json:"can_manage"`
	CanModerate bool         `json:"can_moderate"`
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "Please sign in.")
		return
	}
	guilds := []guildInfo{}
	// Collected first: the loop holds the cache's lock, and looking at the cache again inside it can deadlock the bot.
	for _, g := range slices.Collect(s.app.Client.Caches.Guilds()) {
		member, err := s.member(r.Context(), g.ID, userID)
		if err != nil {
			s.fail(w, &request{Request: r}, err)
			return
		}
		if member == nil {
			continue
		}
		guilds = append(guilds, guildInfo{ID: g.ID, Name: g.Name, Icon: g.IconURL(discord.WithSize(64)), Members: g.MemberCount,
			CanManage:   member.Permissions.Has(discord.PermissionManageGuild),
			CanModerate: member.Permissions.Has(discord.PermissionModerateMembers)})
	}
	slices.SortFunc(guilds, func(a, b guildInfo) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	people := s.people(r.Context(), 0, userID)
	writeJSON(w, http.StatusOK, map[string]any{"user": people[userID], "guilds": guilds})
}

// ---- membership ----

type memberKey struct{ guild, user snowflake.ID }

type memberEntry struct {
	member  *discord.Member // nil = not in the server
	expires time.Time
}

type memberCache struct {
	mu      sync.Mutex
	entries map[memberKey]memberEntry
}

func newMemberCache() *memberCache { return &memberCache{entries: map[memberKey]memberEntry{}} }

// member returns userID's membership with current permissions, or nil if the bot isn't in the server or
// the user isn't. It asks Discord rather than the gateway cache, which only holds members it has seen.
func (s *Server) member(ctx context.Context, guildID, userID snowflake.ID) (*discord.ResolvedMember, error) {
	if _, ok := s.app.Client.Caches.Guild(guildID); !ok {
		return nil, nil
	}
	key := memberKey{guildID, userID}
	c := s.members
	c.mu.Lock()
	entry, ok := c.entries[key]
	c.mu.Unlock()
	if now := time.Now(); !ok || now.After(entry.expires) {
		m, err := s.app.Client.Rest.GetMember(guildID, userID, rest.WithCtx(ctx))
		var re *rest.Error
		if errors.As(err, &re) && re.Response != nil && re.Response.StatusCode == http.StatusNotFound {
			m, err = nil, nil
		}
		if err != nil {
			return nil, err
		}
		entry = memberEntry{member: m, expires: now.Add(memberLife)}
		c.mu.Lock()
		for k, e := range c.entries {
			if now.After(e.expires) {
				delete(c.entries, k)
			}
		}
		c.entries[key] = entry
		c.mu.Unlock()
	}
	if entry.member == nil {
		return nil, nil
	}
	return &discord.ResolvedMember{Member: *entry.member, Permissions: s.app.Client.Caches.MemberPermissions(*entry.member)}, nil
}
