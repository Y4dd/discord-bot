package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/disgoorg/disgo/rest"
)

func TestWaitForDiscord(t *testing.T) {
	offline := fmt.Errorf("request: %w", &net.DNSError{Err: "no such host"})
	status := func(code int) error { return &rest.Error{Response: &http.Response{StatusCode: code}} }
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, c := range []struct {
		name string
		errs []error // what each try gives
		took time.Duration
	}{
		{"online", []error{nil}, 0},
		{"offline at first", []error{offline, offline, status(503), nil}, 7 * time.Second},
		{"wrong token", []error{status(401)}, 0},
		{"something else", []error{offline, errors.New("bad intents")}, time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start, tries := time.Now(), 0
				err := WaitForDiscord(t.Context(), logger, func() error { tries++; return c.errs[tries-1] })
				if want := c.errs[len(c.errs)-1]; !errors.Is(err, want) || tries != len(c.errs) || time.Since(start) != c.took {
					t.Errorf("%v after %d tries and %s, want %v after %d and %s", err, tries, time.Since(start), want, len(c.errs), c.took)
				}
			})
		})
	}
	synctest.Test(t, func(t *testing.T) { // stopped while it waits
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		start := time.Now()
		if err := WaitForDiscord(ctx, logger, func() error { return offline }); err == nil || time.Since(start) != time.Hour {
			t.Errorf("%v after %s", err, time.Since(start))
		}
	})
}
