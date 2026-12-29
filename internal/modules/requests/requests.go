// Package requests implements /request, a DM-only command that asks Seerr for a movie or show.
// Seerr is reached through a Unix socket whose proxy adds the API key, so the bot never holds it.
package requests

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/handler"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/discord-bot/internal/app"
)

type Module struct {
	app  *app.App
	http *http.Client
}

func New(a *app.App) *Module {
	return &Module{app: a, http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", a.Config.SeerrSocket)
		},
	}}}
}

func (m *Module) Name() string { return "requests" }

func (m *Module) Commands() []discord.ApplicationCommandCreate {
	if m.app.Config.SeerrSocket == "" || len(m.app.Config.RequestUserIDs) == 0 {
		return nil
	}
	return []discord.ApplicationCommandCreate{
		discord.SlashCommandCreate{
			Name: "request", Description: "Request a movie or show", Contexts: app.DMOnly,
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionString{Name: "title", Description: "Start typing, then pick from the list", Required: true, Autocomplete: true},
			},
		},
	}
}

func (m *Module) Register(r handler.Router) {
	r.SlashCommand("/request", m.request)
	r.Autocomplete("/request", m.autocomplete)
}

func (m *Module) allowed(id snowflake.ID) error {
	if !slices.Contains(m.app.Config.RequestUserIDs, id) {
		return app.Errorf("You aren't allowed to request titles.")
	}
	return nil
}

func (m *Module) autocomplete(e *handler.AutocompleteEvent) error {
	if err := m.allowed(e.User().ID); err != nil {
		return err
	}
	// Discord drops autocomplete answers after 3 seconds.
	ctx, cancel := context.WithTimeout(e.Ctx, 2500*time.Millisecond)
	defer cancel()
	choices, err := m.search(ctx, e.Data.String("title"))
	if err != nil {
		return err
	}
	return e.AutocompleteResult(choices)
}

func (m *Module) request(d discord.SlashCommandInteractionData, e *handler.CommandEvent) error {
	if err := m.allowed(e.User().ID); err != nil {
		return err
	}
	if err := e.DeferCreateMessage(true); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(e.Ctx, 30*time.Second)
	defer cancel()
	msg, err := m.submit(ctx, d.String("title"))
	if err != nil {
		return err
	}
	_, err = e.UpdateInteractionResponse(discord.MessageUpdate{Content: &msg})
	return err
}

// search returns movies and shows as choices with values like "movie:603" or "tv:1399".
func (m *Module) search(ctx context.Context, query string) ([]discord.AutocompleteChoice, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	// Seerr rejects "+" for a space.
	q := strings.ReplaceAll(url.QueryEscape(query), "+", "%20")
	var res struct {
		Results []struct {
			ID           int    `json:"id"`
			MediaType    string `json:"mediaType"`
			Title        string `json:"title"` // movies
			ReleaseDate  string `json:"releaseDate"`
			Name         string `json:"name"` // shows
			FirstAirDate string `json:"firstAirDate"`
		} `json:"results"`
	}
	status, err := m.call(ctx, http.MethodGet, "/api/v1/search?page=1&query="+q, nil, &res)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, m.unavailable("search", slog.Int("status", status))
	}
	var choices []discord.AutocompleteChoice
	for _, r := range res.Results {
		kind, title, date := "Movie", r.Title, r.ReleaseDate
		if r.MediaType == "tv" {
			kind, title, date = "Show", r.Name, r.FirstAirDate
		} else if r.MediaType != "movie" {
			continue
		}
		if len(date) >= 4 {
			kind += ", " + date[:4]
		}
		// Discord allows 100 characters; cut the title so the type and year stay visible.
		if t := []rune(title); len(t) > 80 {
			title = string(t[:79]) + "…"
		}
		choices = append(choices, discord.AutocompleteChoiceString{
			Name: title + " (" + kind + ")", Value: r.MediaType + ":" + strconv.Itoa(r.ID),
		})
		if len(choices) == 25 {
			break
		}
	}
	return choices, nil
}

// submit requests the title behind an autocomplete value and returns the reply.
func (m *Module) submit(ctx context.Context, value string) (string, error) {
	kind, idText, _ := strings.Cut(value, ":")
	id, err := strconv.Atoi(idText)
	if err != nil || id <= 0 || (kind != "movie" && kind != "tv") {
		return "", app.Errorf("Pick a title from the list that appears while you type.")
	}
	body := map[string]any{"mediaType": kind, "mediaId": id}
	if kind == "tv" {
		body["seasons"] = "all"
	}
	var res struct {
		Status  int    `json:"status"`
		Message string `json:"message"`
	}
	status, err := m.call(ctx, http.MethodPost, "/api/v1/request", body, &res)
	if err != nil {
		return "", err
	}
	switch {
	case status == http.StatusCreated && res.Status == 1:
		return "✅ Requested. It still needs approval in Seerr.", nil
	case status == http.StatusCreated:
		return "✅ Requested. You'll get a ping when it's ready to watch.", nil
	case status == http.StatusAccepted || status == http.StatusConflict:
		return "", app.Errorf("That was already requested or is already in the library.")
	case status == http.StatusForbidden && res.Message != "":
		return "", app.Errorf("Seerr refused: %s", res.Message) // quota or permission
	}
	return "", m.unavailable("request", slog.Int("status", status), slog.String("message", res.Message))
}

// call sends a request to Seerr and decodes its JSON answer into out.
func (m *Module) call(ctx context.Context, method, path string, in, out any) (int, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://seerr"+path, body)
	if err != nil {
		return 0, err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := m.http.Do(req)
	if err != nil {
		return 0, m.unavailable(method, slog.Any("err", err))
	}
	defer resp.Body.Close()
	// The proxy's own errors are HTML; the status is enough for those.
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil && resp.StatusCode < 300 {
		return 0, m.unavailable(method, slog.Any("err", err))
	}
	return resp.StatusCode, nil
}

func (m *Module) unavailable(action string, attrs ...any) error {
	m.app.Logger.Warn("seerr "+action+" failed", attrs...)
	return app.Errorf("Seerr isn't answering properly right now. Try again in a minute.")
}
