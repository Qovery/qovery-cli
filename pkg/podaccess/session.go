package podaccess

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/qovery/qovery-client-go"

	"github.com/qovery/qovery-cli/utils"
)

const (
	reasonPinDenied         = "pin_denied"
	reasonStreamFailed      = "stream_failed"
	reasonCredentialExpired = "credential_expired"

	// Right after the issue, an API server may not know the credential's pin yet.
	pinWindow        = 3 * time.Second
	pinRetryInterval = 250 * time.Millisecond
	expiryWarning    = 5 * time.Minute
)

type clock struct {
	now   func() time.Time
	sleep func(ctx context.Context, d time.Duration) bool
	after func(d time.Duration, f func()) (stop func() bool)
}

var systemClock = clock{
	now:   time.Now,
	sleep: sleepContext,
	after: func(d time.Duration, f func()) func() bool { return time.AfterFunc(d, f).Stop },
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (f *fallbackError) cachedPerCluster() bool {
	return f.reason == reasonAPIUnreachable || f.reason == reasonTLSUntrusted
}

// asFallback reads an error of the connection to the pod as a reason to retry, then to use the relay, with the API
// server's own text.
func asFallback(err error) *fallbackError {
	var fb *fallbackError
	if errors.As(err, &fb) {
		return fb
	}
	return &fallbackError{reason: reasonStreamFailed, message: shorten(err.Error()), retry: true}
}

// failed reports a failure of the direct path that is retried or handed to the relay, with its detail.
func (n *notifier) failed(f *fallbackError, then string) {
	n.say("Direct access failed (%s): %s.", printable(f.reason), then)
	if f.message != "" {
		n.say("%s", printable(f.message))
	}
}

func shorten(text string) string {
	if runes := []rune(text); len(runes) > maxAnswer {
		return string(runes[:maxAnswer]) + "..."
	}
	return text
}

// commandFailed tells what the pod's exec reported on its error stream, a command not found for one, from a lost
// connection: client-go returns the first as plain text and wraps the transport's error in the second.
func commandFailed(err error) bool {
	var netErr net.Error
	var closeErr *websocket.CloseError
	return err != nil && errors.Unwrap(err) == nil && !errors.As(err, &netErr) && !errors.As(err, &closeErr) &&
		!errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF)
}

// upgradeWatcher calls upgraded once the API server switched protocols: the command then runs in the pod.
type upgradeWatcher struct {
	rt       http.RoundTripper
	upgraded func()
}

func (u upgradeWatcher) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := u.rt.RoundTrip(req)
	if err == nil && res.StatusCode == http.StatusSwitchingProtocols && u.upgraded != nil {
		u.upgraded()
	}
	return res, err
}

// direct is what a direct shell and a direct port-forward share: one credential per connection.
type direct struct {
	issue     issuer
	probe     func(context.Context, *credential) error
	cache     *reachability
	clock     clock
	notice    *notifier
	clusterID string
}

func newDirect(clusterID string, notice *notifier) *direct {
	return &direct{
		issue:     newIssuer(qoveryClient, time.Now),
		probe:     probe,
		cache:     defaultReachability(),
		clock:     systemClock,
		notice:    notice,
		clusterID: clusterID,
	}
}

// qoveryClient refreshes the Qovery token when it has expired.
func qoveryClient() (*qovery.APIClient, error) {
	tokenType, token, err := utils.GetAccessToken(false)
	if err != nil {
		return nil, err
	}
	return utils.GetQoveryClient(tokenType, token), nil
}

// issueReachable issues a credential whose API server answers. A cluster cached as unreachable skips the issue.
func (d *direct) issueReachable(ctx context.Context, req issueRequest) (*credential, error) {
	if reason, ok := d.cache.lookup(d.clusterID); ok {
		return nil, &fallbackError{reason: reason}
	}
	cred, err := d.issue(ctx, req)
	if err != nil {
		return nil, err
	}
	if err := d.probe(ctx, cred); err != nil {
		if fb := asFallback(err); fb.cachedPerCluster() {
			d.cache.remember(d.clusterID, fb.reason)
		}
		return nil, err
	}
	return cred, nil
}

// retryPinDenial retries a 403 with the same credential until pinWindow after its issue.
func (d *direct) retryPinDenial(ctx context.Context, cred *credential, connect func() error) error {
	for {
		err := connect()
		if !isForbidden(err) {
			return err
		}
		if d.clock.now().Sub(cred.received) >= pinWindow {
			return &fallbackError{reason: reasonPinDenied, retry: true}
		}
		if !d.clock.sleep(ctx, pinRetryInterval) {
			return ctx.Err()
		}
	}
}

// untilExpiry warns 5 minutes before the credential's deadline, or at once when less is left, and closes the
// connection at the deadline. A credential already past it never connects: it is a failure, retried with backoff.
func (d *direct) untilExpiry(ctx context.Context, cred *credential, what string, connect func(context.Context) error) (bool, error) {
	left := cred.Deadline.Sub(d.clock.now())
	if left <= 0 {
		return false, &fallbackError{reason: reasonCredentialExpired, retry: true}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var expired atomic.Bool
	warn := func(in string) {
		d.notice.say("Direct access credential expires in %s: %s closes at %s.", in, what, cred.Deadline.Format(time.TimeOnly))
	}
	if left > expiryWarning {
		stop := d.clock.after(left-expiryWarning, func() { warn("5 minutes") })
		defer stop()
	} else {
		warn(left.Round(time.Second).String())
	}
	stop := d.clock.after(left, func() {
		expired.Store(true)
		cancel()
	})
	defer stop()
	err := connect(ctx)
	return expired.Load(), err
}
