// Command preview serves the dashboard with made-up data, already signed in as a server owner.
// It needs no Discord token, only listens on this machine, and forgets everything on exit.
//
//	go run -tags nodave ./cmd/preview
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/Y4dd/discord-bot/internal/web/demo"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	dir, err := os.MkdirTemp("", "bot-preview-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	env, err := demo.New(ctx, dir, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	if err != nil {
		return err
	}
	if err := env.Seed(ctx); err != nil {
		return err
	}
	cookie, err := env.Server.NewSession(ctx, demo.Owner)
	if err != nil {
		return err
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8090"
	}
	app := env.Server.Handler()
	srv := &http.Server{Addr: net.JoinHostPort("127.0.0.1", port), Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/auth/login" { // no real sign-in here
			http.SetCookie(w, cookie)
			if r.URL.Path != "/" {
				http.Redirect(w, r, "/", http.StatusFound)
				return
			}
		}
		app.ServeHTTP(w, r)
	})}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	fmt.Println("dashboard preview: http://localhost:" + port)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}
