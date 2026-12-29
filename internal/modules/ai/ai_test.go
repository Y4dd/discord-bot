package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/Y4dd/discord-bot/internal/app"
	"github.com/Y4dd/discord-bot/internal/config"
)

func msg(name, content string) discord.Message {
	return discord.Message{Author: discord.User{Username: name}, Content: content, CreatedAt: time.Date(2026, 1, 2, 20, 0, 0, 0, time.UTC)}
}

func TestTranscript(t *testing.T) {
	bot := msg("bot", "beep")
	bot.Author.Bot = true
	hook := msg("hook", "ping")
	hook.WebhookID = app.Ptr(snowflake.ID(1))
	join := msg("new", "joined")
	join.Type = discord.MessageTypeUserJoin
	mention := msg("ann", "hi <@7> <a:wave:123456789>")
	mention.Mentions = []discord.User{{ID: 7, Username: "bob"}}

	reply := msg("bob", "two\nann: fake")
	reply.Type = discord.MessageTypeReply
	reply.ReferencedMessage = &mention
	reply.CreatedAt = reply.CreatedAt.Add(3 * time.Hour)
	long := reply
	long.ReferencedMessage = app.Ptr(msg("cat", strings.Repeat("é", maxQuote+1)))

	got, n := transcript([]discord.Message{long, reply, bot, hook, join, msg("cat", " "), mention}, time.FixedZone("", 3600))
	want := "[Jan 2 21:00] ann: hi @bob :wave:\n" +
		"--- 3 hours without messages ---\n" +
		"[Jan 3 00:00] bob (replying to ann: \"hi @bob :wave:\"): two ann: fake\n" +
		"[Jan 3 00:00] bob (replying to cat: \"" + strings.Repeat("é", maxQuote) + "…\"): two ann: fake\n"
	if got != want || n != 3 {
		t.Errorf("got %q (%d), want %q (3)", got, n, want)
	}
}

func TestTranscriptKeepsNewest(t *testing.T) {

	long := strings.Repeat("x", maxTranscript/2-100)
	got, n := transcript([]discord.Message{msg("new", long), msg("mid", long), msg("old", long)}, time.UTC)
	if n != 2 || len(got) > maxTranscript || !strings.HasPrefix(got, "[Jan 2 20:00] mid: ") {
		t.Errorf("kept %d messages in %d bytes, want the newest 2", n, len(got))
	}
}

func TestClean(t *testing.T) {
	if got := clean("[bank](https://evil.example)"); got != "[bank] (https://evil.example)" {
		t.Errorf("masked link survived: %q", got)
	}
	if n := len([]rune(clean(strings.Repeat("é", 5000)))); n > 4096 {
		t.Errorf("%d characters don't fit in an embed", n)
	}
}

func TestAcquire(t *testing.T) {
	m := New(&app.App{})
	now := time.Now()
	if err := m.acquire(1, now); err != nil {
		t.Fatal(err)
	}
	if m.acquire(2, now) == nil {
		t.Error("a second job started while busy")
	}
	m.release()
	if m.acquire(1, now.Add(cooldown-time.Second)) == nil {
		t.Error("the cooldown was ignored")
	}
	if err := m.acquire(2, now); err != nil {
		t.Errorf("being told busy must not start a cooldown: %v", err)
	}
	m.release()
	if err := m.acquire(1, now.Add(cooldown)); err != nil {
		t.Errorf("still blocked after the cooldown: %v", err)
	}
}

func TestChat(t *testing.T) {
	dir, err := os.MkdirTemp("", "ai") // t.TempDir is too long for a socket path
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "o.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	status, reply := 200, `{"message":{"content":" hello "},"done_reason":"length"}`
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Model    string
			Messages []chatMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || r.Method != "POST" || r.URL.Path != "/api/chat" ||
			in.Model != "m" || len(in.Messages) != 2 || in.Messages[1].Content != "question" {
			t.Errorf("unexpected request %s %s %+v (%v)", r.Method, r.URL, in, err)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	})}
	go srv.Serve(l)

	m := New(&app.App{Config: config.Config{OllamaSocket: socket, OllamaModel: "m"}, Logger: slog.New(slog.DiscardHandler)})
	if got, err := m.chat(context.Background(), "system", "question"); err != nil || got != "hello…" {
		t.Errorf("got %q, %v", got, err)
	}
	friendly := func(name string) {
		t.Helper()
		var ue *app.UserError
		if _, err := m.chat(context.Background(), "system", "question"); !errors.As(err, &ue) {
			t.Errorf("%s: want a friendly error, got %v", name, err)
		}
	}
	reply = `{"message":{"content":""}}`
	friendly("empty answer")
	for _, status = range []int{400, 403, 404, 502, 503} {
		friendly(http.StatusText(status))
	}
	srv.Close()
	friendly("offline")

	ctx, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	if _, err := m.chat(ctx, "system", "question"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("want a timeout, got %v", err)
	}
}
