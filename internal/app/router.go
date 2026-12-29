package app

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"

	"github.com/disgoorg/disgo/handler"
)

// NewRouter builds the root interaction router. Handlers run in their own goroutine, and both
// returned errors and panics are explained to the user by ErrorHandler.
func NewRouter(ctx context.Context, logger *slog.Logger) *handler.Mux {
	r := handler.New()
	r.Use(async(logger, ErrorHandler(logger)))
	r.DefaultContext(func() context.Context { return ctx })
	return r
}

// async runs the next handler in a goroutine. disgo's own middleware.Go is unsuitable: it doesn't
// recover panics (which would kill the process) and its errors never reach the router's error handler.
func async(logger *slog.Logger, onError handler.ErrorHandler) handler.Middleware {
	return func(next handler.Handler) handler.Handler {
		return func(e *handler.InteractionEvent) error {
			go func() {
				// Last resort, in case reporting the error panics too.
				defer func() {
					if r := recover(); r != nil {
						logPanic(logger, "panic in error handler", r)
					}
				}()
				if err := callRecovered(logger, next, e); err != nil {
					onError(e, err)
				}
			}()
			return nil
		}
	}
}

func callRecovered(logger *slog.Logger, next handler.Handler, e *handler.InteractionEvent) (err error) {
	defer func() {
		if r := recover(); r != nil {
			logPanic(logger, "panic in interaction handler", r)
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return next(e)
}

func logPanic(logger *slog.Logger, msg string, r any) {
	logger.Error(msg, slog.Any("panic", r), slog.String("stack", string(debug.Stack())))
}
