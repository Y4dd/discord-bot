package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/disgoorg/disgo/rest"
)

func restErr(status int, code rest.JSONErrorCode, msg string) error {
	return &rest.Error{Response: &http.Response{StatusCode: status, Status: http.StatusText(status)}, Code: code, Message: msg}
}

func TestExplain(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		contains string
		internal bool
	}{
		{"user error passes through", Errorf("Nope."), "Nope.", false},
		{"wrapped missing permission", fmt.Errorf("kick: %w", restErr(403, rest.JSONErrorCodeLackPermissionsToPerformAction, "Missing Permissions")), "missing a permission", false},
		{"missing access", restErr(403, rest.JSONErrorCodeMissingAccess, "Missing Access"), "can't access", false},
		{"deleted role", restErr(404, rest.JSONErrorCodeUnknownRole, "Unknown Role"), "role involved no longer exists", false},
		{"closed DMs", restErr(400, rest.JSONErrorCodeCannotSendMessagesToThisUser, ""), "DMs are closed", false},
		{"invalid input", restErr(400, rest.JSONErrorCodeInvalidFormBody, "Invalid Form Body"), "Invalid Form Body", false},
		{"rate limited", restErr(429, 0, ""), "rate-limiting", false},
		{"discord outage", restErr(502, 0, ""), "having problems", false},
		{"timeout", fmt.Errorf("x: %w", context.DeadlineExceeded), "timed out", false},
		{"offline", fmt.Errorf("x: %w", &url.Error{Op: "Get", URL: "https://discord.com", Err: syscall.ECONNREFUSED}), "connection dropped", false},
		{"slow connection", &url.Error{Op: "Get", URL: "https://discord.com", Err: context.DeadlineExceeded}, "timed out", false},
		{"full disk", &os.PathError{Op: "write", Path: "x", Err: syscall.ENOSPC}, "unexpected", true},
		{"db busy", errors.New("database is locked (5) (SQLITE_BUSY)"), "database was busy", false},
		{"unknown", errors.New("boom"), "unexpected", true},
		{"unmapped discord error", restErr(400, 12345, "Something odd"), "Something odd", true},
	}
	for _, c := range cases {
		ex := Explain(c.err)
		if !strings.Contains(ex.Message, c.contains) || ex.Internal != c.internal {
			t.Errorf("%s: Explain = %+v; want message containing %q, internal=%v", c.name, ex, c.contains, c.internal)
		}
	}
	if ex := Explain(restErr(403, rest.JSONErrorCodeLackPermissionsToPerformAction, "")); ex.Hint == "" {
		t.Error("permission errors should come with a hint")
	}
}
