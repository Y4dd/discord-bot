package app

import (
	"errors"
	"net/http"

	"github.com/disgoorg/disgo/rest"
)

// IsNotFound reports whether err is a Discord 404 (unknown message/member/ban/...).
func IsNotFound(err error) bool { return restStatus(err) == http.StatusNotFound }

// IsForbidden reports whether err is a Discord 403 (missing permissions, DMs closed, ...).
func IsForbidden(err error) bool { return restStatus(err) == http.StatusForbidden }

// IsInvalid reports whether err is a Discord 400 (it refused the request's content).
func IsInvalid(err error) bool { return restStatus(err) == http.StatusBadRequest }

func restStatus(err error) int {
	var re *rest.Error
	if errors.As(err, &re) && re.Response != nil {
		return re.Response.StatusCode
	}
	return 0
}
