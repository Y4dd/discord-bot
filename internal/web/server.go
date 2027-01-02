// Package web serves the dashboard: a small JSON API over the bot's modules plus an embedded
// single-page app. Users sign in with Discord and get the same rights as with slash commands.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/jester/internal/app"
	"github.com/Y4dd/jester/internal/modules/events"
	"github.com/Y4dd/jester/internal/modules/moderation"
	"github.com/Y4dd/jester/internal/modules/music"
)

//go:embed static
var staticFiles embed.FS

const maxBody = 64 << 10

type Server struct {
	app     *app.App
	music   *music.Module
	cases   *moderation.CaseStore
	events  *events.Store
	members *memberCache
	names   *nameCache
	secure  bool // served over HTTPS
	started time.Time
	logger  *slog.Logger
}

func New(a *app.App, m *music.Module) *Server {
	u, err := url.Parse(a.Config.WebURL)
	return &Server{
		app: a, music: m, cases: moderation.NewCaseStore(a.DB), events: events.NewStore(a.DB),
		members: newMemberCache(), names: newNameCache(),
		secure: err == nil && u.Scheme == "https", started: time.Now(),
		logger: a.Logger.With(slog.String("component", "web")),
	}
}

// Run serves the dashboard until ctx is cancelled.
func (s *Server) Run(ctx context.Context) error {
	srv := &http.Server{
		Addr: s.app.Config.WebAddr, Handler: s.Handler(),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	s.logger.Info("dashboard is running", slog.String("addr", srv.Addr), slog.String("url", s.app.Config.WebURL))
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Handler returns the complete HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	static, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic(err)
	}
	files := http.FileServerFS(static)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache") // embedded files have no modification time
		files.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })

	mux.HandleFunc("GET /auth/login", s.login)
	mux.HandleFunc("GET /auth/callback", s.callback)
	mux.HandleFunc("POST /auth/logout", s.logout)
	mux.HandleFunc("GET /api/me", s.me)

	guild := func(pattern string, need discord.Permissions, h guildHandler) {
		method, path, _ := strings.Cut(pattern, " ")
		mux.HandleFunc(method+" /api/guilds/{guild}"+path, s.guild(need, h))
	}
	guild("GET /overview", 0, s.overview)
	guild("GET /leaderboard", 0, s.leaderboard)
	guild("GET /events", 0, s.listEvents)

	guild("GET /music", 0, s.musicState)
	guild("POST /music/{action}", 0, s.musicAction)

	guild("GET /playlists", 0, s.listPlaylists)
	guild("POST /playlists", 0, s.createPlaylist)
	guild("GET /playlists/{id}", 0, s.showPlaylist)
	guild("PATCH /playlists/{id}", 0, s.renamePlaylist)
	guild("DELETE /playlists/{id}", 0, s.deletePlaylist)
	guild("POST /playlists/{id}/play", 0, s.playPlaylist)
	guild("POST /playlists/{id}/tracks", 0, s.addToPlaylist)
	guild("PATCH /playlists/{id}/tracks/{track}", 0, s.movePlaylistTrack)
	guild("DELETE /playlists/{id}/tracks/{track}", 0, s.removePlaylistTrack)

	guild("GET /cases", discord.PermissionModerateMembers, s.listCases)
	guild("PATCH /cases/{no}", discord.PermissionModerateMembers, s.editCase)
	guild("POST /cases/{no}/revoke", discord.PermissionModerateMembers, s.revokeCase)

	guild("GET /settings", discord.PermissionManageGuild, s.getSettings)
	guild("PATCH /settings", discord.PermissionManageGuild, s.updateSettings)

	// Rejects state-changing requests coming from other sites.
	return securityHeaders(http.NewCrossOriginProtection().Handler(mux))
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: https://cdn.discordapp.com https://i.ytimg.com; "+
			"frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// ---- requests ----

// request is an API call by a verified member of a server the bot is in.
type request struct {
	*http.Request
	guildID snowflake.ID
	member  *discord.ResolvedMember
}

func (r *request) can(p discord.Permissions) bool { return r.member.Permissions.Has(p) }

func (r *request) pathInt(name string) (int64, error) {
	n, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil {
		return 0, app.Errorf("Invalid %s.", name)
	}
	return n, nil
}

// page returns the 1-based ?page parameter.
func (r *request) page() int {
	n, _ := strconv.Atoi(r.URL.Query().Get("page"))
	return min(max(n, 1), 1_000_000)
}

func (r *request) decode(v any) error {
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, maxBody)).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return app.Errorf("Invalid request.")
	}
	return nil
}

type guildHandler func(r *request) (any, error)

// guild wraps a handler with the login, membership and permission checks every server page needs.
func (s *Server) guild(need discord.Permissions, h guildHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := s.session(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "Please sign in.")
			return
		}
		guildID, err := snowflake.Parse(r.PathValue("guild"))
		if err != nil {
			writeError(w, http.StatusNotFound, "Server not found.")
			return
		}
		member, err := s.member(r.Context(), guildID, userID)
		if err != nil {
			s.fail(w, &request{Request: r, guildID: guildID, member: member}, err)
			return
		}
		if member == nil {
			writeError(w, http.StatusNotFound, "Server not found.") // don't reveal whether the bot is in it
			return
		}
		if !member.Permissions.Has(need) {
			writeError(w, http.StatusForbidden, "You don't have permission to do that in this server.")
			return
		}
		out, err := h(&request{Request: r, guildID: guildID, member: member})
		if err != nil {
			s.fail(w, &request{Request: r, guildID: guildID, member: member}, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}

func (s *Server) fail(w http.ResponseWriter, r *request, err error) {
	if r.Context().Err() != nil {
		return // the browser went away
	}
	ex := app.Explain(err)
	status := http.StatusBadRequest
	if ex.Internal {
		status = http.StatusInternalServerError
		s.logger.Error("request failed", slog.String("method", r.Method), slog.String("path", r.URL.Path), slog.Any("err", err))
		ex.Hint = "Try again. If it keeps happening, check the bot's logs."
	}
	msg := ex.Message
	if ex.Hint != "" {
		msg += " " + ex.Hint
	}
	writeError(w, status, s.plain(r, msg))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	if v == nil {
		v = struct{}{}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

type message struct {
	Message string `json:"message"`
}

var (
	mention  = regexp.MustCompile(`<(#|@&)(\d+)>`)
	markdown = strings.NewReplacer("**", "", "`", "")
)

// plain turns a message written for Discord into plain text: mentions become names.
func (s *Server) plain(r *request, msg string) string {
	msg = mention.ReplaceAllStringFunc(msg, func(m string) string {
		parts := mention.FindStringSubmatch(m)
		id, _ := snowflake.Parse(parts[2])
		if parts[1] == "#" {
			return s.channelFor(r, id)
		}
		if role, ok := s.app.Client.Caches.Role(r.guildID, id); ok {
			return "@" + role.Name
		}
		return "@deleted-role"
	})
	return markdown.Replace(msg)
}

// channelFor names a channel, unless it is hidden from the signed-in member.
func (s *Server) channelFor(r *request, id snowflake.ID) string {
	if _, ok := s.app.Client.Caches.Channel(id); ok && !s.canSee(r, id) {
		return "a channel you can't see"
	}
	return "#" + s.channelName(id)
}

func (s *Server) channelName(id snowflake.ID) string {
	if ch, ok := s.app.Client.Caches.Channel(id); ok {
		return ch.Name()
	}
	return "unknown-channel"
}
