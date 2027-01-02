package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/disgoorg/disgo/rest"
)

// Explained is a failure described for the person who ran the command.
type Explained struct {
	Message string // what went wrong
	Hint    string // what they can do about it (optional)
	// Internal marks unexpected errors: logged with a reference code the user can pass on.
	Internal bool
}

// Explain turns an error into something a Discord user can act on.
func Explain(err error) Explained {
	var ue *UserError
	if errors.As(err, &ue) {
		return Explained{Message: ue.Msg}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return Explained{Message: "That took too long and timed out.", Hint: "Please try again in a moment."}
	}
	var offline *url.Error // no answer at all. Not net.Error: a full disk is one too
	if errors.As(err, &offline) {
		return Explained{Message: "I couldn't get through, because the connection dropped.", Hint: "Try again in a minute."}
	}
	var re *rest.Error
	if errors.As(err, &re) {
		return explainDiscord(re)
	}
	if msg := err.Error(); strings.Contains(msg, "SQLITE_BUSY") || strings.Contains(msg, "database is locked") {
		return Explained{Message: "The bot's database was busy.", Hint: "Please try again."}
	}
	return Explained{
		Message:  "Something unexpected went wrong on my side.",
		Hint:     "Try again. If it keeps happening, give an admin the reference below so they can find it in the bot's logs.",
		Internal: true,
	}
}

func explainDiscord(re *rest.Error) Explained {
	switch re.Code {
	case rest.JSONErrorCodeLackPermissionsToPerformAction:
		return Explained{
			Message: "Discord says I'm missing a permission I need for this.",
			Hint:    "Ask an admin to check my role's permissions in this channel, and that my role is above any roles involved (Server Settings → Roles).",
		}
	case rest.JSONErrorCodeMissingAccess:
		return Explained{
			Message: "I can't access the channel involved.",
			Hint:    "Make sure I can **View Channel** and **Send Messages** there.",
		}
	case rest.JSONErrorCodeUnknownChannel:
		return Explained{Message: "A channel involved no longer exists.", Hint: "If it was configured with `/config`, set a new one."}
	case rest.JSONErrorCodeUnknownRole:
		return Explained{Message: "A role involved no longer exists.", Hint: "If it was configured with `/config` or a role panel, update it."}
	case rest.JSONErrorCodeUnknownMember:
		return Explained{Message: "That member isn't in the server anymore."}
	case rest.JSONErrorCodeUnknownMessage:
		return Explained{Message: "The message involved was deleted."}
	case rest.JSONErrorCodeUnknownBan:
		return Explained{Message: "That user isn't banned."}
	case rest.JSONErrorCodeCannotSendMessagesToThisUser, rest.JSONErrorCodeCannotSendMessagesToThisUserDueToHavingNoMutualGuilds:
		return Explained{Message: "I can't send that user a DM (their DMs are closed)."}
	case rest.JSONErrorCodeInvalidFormBody:
		return Explained{
			Message: "Discord rejected the request: " + strings.TrimSuffix(re.Message, "."),
			Hint:    "Check what you entered (length and format) and try again.",
		}
	}
	if re.Code >= 30000 && re.Code < 40000 {
		return Explained{Message: "A Discord limit was reached: " + re.Message + "."}
	}
	status := 0
	if re.Response != nil {
		status = re.Response.StatusCode
	}
	switch {
	case status == http.StatusTooManyRequests:
		return Explained{Message: "Discord is rate-limiting me right now.", Hint: "Wait a few seconds and try again."}
	case status >= 500:
		return Explained{Message: "Discord is having problems right now.", Hint: "Try again in a minute."}
	case status == http.StatusForbidden:
		return Explained{Message: "Discord didn't allow that action.", Hint: "It's usually a missing permission for my role."}
	case re.Message != "":
		return Explained{Message: "Discord rejected the request: " + strings.TrimSuffix(re.Message, ".") + ".", Internal: true}
	}
	return Explained{Message: fmt.Sprintf("Discord returned an error (HTTP %d).", status), Internal: true}
}

// newRef returns a short random code that ties a user-visible error to a log line.
func newRef() string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
