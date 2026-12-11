package podaccess

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
)

// Reasons the CLI gives on its own. q-core's 409 reasons are printed as sent.
const (
	reasonRouteAbsent     = "route_absent"
	reasonRateLimited     = "rate_limited"
	reasonIssueFailed     = "issue_failed"
	reasonInvalidResponse = "invalid_response"
	reasonAPIUnreachable  = "api_unreachable"
	reasonTLSUntrusted    = "tls_untrusted"
	reasonProxyFailed     = "proxy_failed"
	reasonUnauthorized    = "unauthorized"
	reasonForbidden       = "forbidden"
)

// errRefused is a signed-out user: the relay can't sign in either, so there is no fallback.
var errRefused = errors.New("pod access refused")

// fallbackError is a failure of the direct path that sends the user to the Qovery relay.
type fallbackError struct {
	reason string
	// message is q-core's text for its reason.
	message string
	retry   bool
	// retryAfter is when q-core lets a new credential through, after a 429.
	retryAfter time.Duration
}

func (f *fallbackError) Error() string { return "direct access unavailable: " + f.reason }

// notifier writes the CLI's own lines, with "\r\n" while the console is raw.
type notifier struct {
	w   io.Writer
	raw atomic.Bool
}

func (n *notifier) say(format string, args ...any) {
	eol := "\n"
	if n.raw.Load() {
		eol = "\r\n"
	}
	_, _ = fmt.Fprintf(n.w, format+eol, args...)
}

func (n *notifier) fallback(f *fallbackError) {
	n.say("Direct access unavailable (%s): using the Qovery relay.", printable(f.reason))
	if f.message != "" {
		n.say("%s", printable(f.message))
	}
}

// printable drops control characters, so text from q-core can't drive the terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}
