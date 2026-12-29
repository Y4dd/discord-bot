package requests

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/discord-bot/internal/app"
	"github.com/Y4dd/discord-bot/internal/config"
)

// fakeSeerr serves h on a Unix socket and returns a module that talks to it.
func fakeSeerr(t *testing.T, h http.HandlerFunc) *Module {
	t.Helper()
	dir, err := os.MkdirTemp("", "s") // t.TempDir paths can exceed the socket path limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return New(&app.App{
		Config: config.Config{SeerrSocket: sock, RequestUserIDs: []snowflake.ID{1}},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
}

func TestAllowlist(t *testing.T) {
	m := New(&app.App{Config: config.Config{SeerrSocket: "x", RequestUserIDs: []snowflake.ID{1}}})
	if m.allowed(1) != nil {
		t.Error("listed user refused")
	}
	if m.allowed(2) == nil {
		t.Error("unlisted user allowed")
	}
	cmds := m.Commands()
	if len(cmds) != 1 {
		t.Fatalf("got %d commands", len(cmds))
	}
	c := cmds[0].(discord.SlashCommandCreate)
	if len(c.Contexts) != 1 || c.Contexts[0] != discord.InteractionContextTypeBotDM {
		t.Errorf("command must be DM-only, got %v", c.Contexts)
	}
	for _, cfg := range []config.Config{{SeerrSocket: "x"}, {RequestUserIDs: []snowflake.ID{1}}} {
		if New(&app.App{Config: cfg}).Commands() != nil {
			t.Errorf("command registered with config %+v", cfg)
		}
	}
}

func TestSearch(t *testing.T) {
	const query = "Don't Look: Up (x) & y+z"
	m := fakeSeerr(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/search" || r.URL.Query().Get("query") != query {
			t.Errorf("bad request %s", r.URL)
		}
		// The characters Seerr's validator refuses in a raw value.
		_, raw, _ := strings.Cut(r.URL.RawQuery, "query=")
		if strings.ContainsAny(raw, ":/?#[]@!$&'()*+,;=") {
			t.Errorf("reserved characters in %q", raw)
		}
		io.WriteString(w, `{"results":[
			{"id":603,"mediaType":"movie","title":"The Matrix","releaseDate":"1999-03-31"},
			{"id":6384,"mediaType":"person","name":"Keanu Reeves"},
			{"id":5,"mediaType":"tv","name":"`+strings.Repeat("é", 200)+`","firstAirDate":""}]}`)
	})
	got, err := m.search(context.Background(), " "+query+" ")
	if err != nil || len(got) != 2 {
		t.Fatalf("got %v, %v", got, err)
	}
	if c := got[0].(discord.AutocompleteChoiceString); c.Name != "The Matrix (Movie, 1999)" || c.Value != "movie:603" {
		t.Errorf("got %+v", c)
	}
	if c := got[1].(discord.AutocompleteChoiceString); c.Value != "tv:5" || len([]rune(c.Name)) > 100 {
		t.Errorf("got %+v", c)
	}
}

func TestSubmit(t *testing.T) {
	for _, tc := range []struct {
		value, wantBody string
		status          int
		reply           string
		want            string // part of the reply or error
		fails           bool
	}{
		{"movie:603", `{"mediaId":603,"mediaType":"movie"}`, 201, `{"status":2}`, "ready to watch", false},
		{"tv:5", `{"mediaId":5,"mediaType":"tv","seasons":"all"}`, 201, `{"status":1}`, "needs approval", false},
		{"tv:5", `{"mediaId":5,"mediaType":"tv","seasons":"all"}`, 202, `{"message":"No seasons available to request"}`, "already", true},
		{"movie:603", `{"mediaId":603,"mediaType":"movie"}`, 409, `{"message":"exists"}`, "already", true},
		{"movie:603", `{"mediaId":603,"mediaType":"movie"}`, 403, `{"message":"Movie Quota exceeded."}`, "Quota", true},
		{"movie:603", `{"mediaId":603,"mediaType":"movie"}`, 403, `<html>`, "isn't answering", true},
		{"movie:603", `{"mediaId":603,"mediaType":"movie"}`, 500, `{}`, "isn't answering", true},
		{"The Matrix", "", 0, "", "Pick a title", true},
		{"person:1", "", 0, "", "Pick a title", true},
		{"movie:-1", "", 0, "", "Pick a title", true},
	} {
		m := fakeSeerr(t, func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if tc.wantBody == "" || r.Method != http.MethodPost || r.URL.Path != "/api/v1/request" || string(body) != tc.wantBody {
				t.Errorf("%s: unexpected %s %s %s", tc.value, r.Method, r.URL, body)
			}
			w.WriteHeader(tc.status)
			io.WriteString(w, tc.reply)
		})
		got, err := m.submit(context.Background(), tc.value)
		if err != nil {
			got = err.Error()
		}
		if (err != nil) != tc.fails || !strings.Contains(got, tc.want) {
			t.Errorf("%s (%d): got %q, %v", tc.value, tc.status, got, err)
		}
	}
}

func TestSeerrDown(t *testing.T) {
	m := New(&app.App{Config: config.Config{SeerrSocket: "missing.sock"}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if _, err := m.search(context.Background(), "x"); err == nil || app.Explain(err).Internal {
		t.Errorf("want a friendly error, got %v", err)
	}
}
