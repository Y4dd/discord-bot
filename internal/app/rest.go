package app

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

// IsNotFound reports whether err is a Discord 404 (unknown message/member/ban/...).
func IsNotFound(err error) bool { return restStatus(err) == http.StatusNotFound }

// IsForbidden reports whether err is a Discord 403 (missing permissions, DMs closed, ...).
func IsForbidden(err error) bool { return restStatus(err) == http.StatusForbidden }

// IsInvalid reports whether err is a Discord 400 (it refused the request's content).
func IsInvalid(err error) bool { return restStatus(err) == http.StatusBadRequest }

// IsMember reports whether the user is in the server. In larger servers the cache only holds members the bot has
// seen, so it asks Discord about the others.
func IsMember(ctx context.Context, client *bot.Client, guildID, userID snowflake.ID) (bool, error) {
	if _, ok := client.Caches.Member(guildID, userID); ok {
		return true, nil
	}
	_, err := client.Rest.GetMember(guildID, userID, rest.WithCtx(ctx))
	if IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

func restStatus(err error) int {
	var re *rest.Error
	if errors.As(err, &re) && re.Response != nil {
		return re.Response.StatusCode
	}
	return 0
}

// WaitForDiscord runs f, and runs it again for as long as Discord can't be reached. Exiting instead isn't safe at startup:
// systemd stops restarting a service that fails 5 times in 10 seconds, such as when the server boots faster than the router.
func WaitForDiscord(ctx context.Context, logger *slog.Logger, f func() error) error {
	for delay := time.Second; ; delay = min(2*delay, time.Minute) {
		err := f()
		var offline net.Error // also what the HTTP client wraps its errors in
		if err == nil || ctx.Err() != nil || !errors.As(err, &offline) && restStatus(err) < http.StatusInternalServerError {
			return err
		}
		logger.Warn("can't reach Discord, trying again", slog.Any("err", err), slog.Duration("in", delay))
		select {
		case <-ctx.Done():
			return err
		case <-time.After(delay):
		}
	}
}
