package podaccess

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilexec "k8s.io/client-go/util/exec"
	streamhttp "k8s.io/streaming/pkg/httpstream"

	"github.com/qovery/qovery-cli/pkg"
)

type fakeTimer struct {
	after time.Duration
	fire  func()
}

type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	sleeps []time.Duration
	timers []fakeTimer
}

func (c *fakeClock) clock() clock {
	return clock{
		now: func() time.Time {
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.now
		},
		sleep: func(ctx context.Context, d time.Duration) bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.sleeps = append(c.sleeps, d)
			c.now = c.now.Add(d)
			return ctx.Err() == nil
		},
		after: func(d time.Duration, f func()) func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.timers = append(c.timers, fakeTimer{after: d, fire: f})
			return func() bool { return true }
		},
	}
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *fakeClock) elapsed() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now.Sub(serverDate)
}

type shellHarness struct {
	// lifetime is how long each issued credential is valid; zero means one hour.
	lifetime time.Duration
	clock    *fakeClock
	out      bytes.Buffer
	issues   int
	tokens   []string
	execAt   []time.Duration
	relays   int
	// relayStdin is what the relay was given to read.
	relayStdin io.Reader
	closed     bool
	exitCode   int
	session    *shellSession
}

// newShellHarness builds a session whose issue and exec are scripted by the call number, from 1.
func newShellHarness(t *testing.T, issue func(n int) error, exec func(h *shellHarness, ctx context.Context, n int, st streams) error) *shellHarness {
	t.Helper()
	h := &shellHarness{clock: &fakeClock{now: serverDate}}
	now := serverDate
	d := &direct{
		probe:  func(context.Context, *credential) error { return nil },
		cache:  testReachability(t, &now),
		clock:  h.clock.clock(),
		notice: &notifier{w: &h.out},
	}
	d.issue = func(context.Context, issueRequest) (*credential, error) {
		h.issues++
		if err := issue(h.issues); err != nil {
			return nil, err
		}
		received := d.clock.now()
		lifetime := time.Hour
		if h.lifetime != 0 {
			lifetime = h.lifetime
		}
		return &credential{token: fmt.Sprintf("token-%d", h.issues), received: received, Deadline: received.Add(lifetime)}, nil
	}
	h.session = &shellSession{
		direct: d,
		req:    shellIssue(),
		streams: func(context.Context) (streams, error) {
			return streams{stdin: strings.NewReader(""), stdout: io.Discard, tty: true}, nil
		},
		relayInput:   func() io.Reader { return nil },
		inputDropper: func() func(context.Context) bool { return nil },
		closeConsole: func() { h.closed = true },
		jitter:       func() float64 { return 0 },
	}
	execs := 0
	h.session.exec = func(ctx context.Context, cred *credential, _ []string, st streams) error {
		execs++
		h.tokens = append(h.tokens, cred.token)
		h.execAt = append(h.execAt, h.clock.elapsed())
		return exec(h, ctx, execs, st)
	}
	return h
}

func (h *shellHarness) run() {
	h.exitCode = h.session.runOrRelay(context.Background(), func(stdin io.Reader) {
		h.relays++
		h.relayStdin = stdin
	})
}

// pipedTerminal is the terminal of a piped stdin holding input, as the real session builds it.
func (h *shellHarness) pipedTerminal(input string) {
	h.use(&terminal{notice: h.session.notice, stdin: strings.NewReader(input)})
}

// rawTerminal is a terminal already in raw mode, with the keyboard that types in it.
func (h *shellHarness) rawTerminal() *io.PipeWriter {
	in, keyboard := io.Pipe()
	data := make(chan []byte)
	go readInput(in, data)
	h.use(&terminal{notice: h.session.notice, isTerminal: true, input: &sharedInput{data: data}})
	return keyboard
}

// turningRawTerminal is a terminal that turns raw on the first connection, as the real one does, with its keyboard.
func (h *shellHarness) turningRawTerminal() *io.PipeWriter {
	in, keyboard := io.Pipe()
	term := &terminal{notice: h.session.notice, isTerminal: true}
	h.use(term)
	h.session.streams = func(ctx context.Context) (streams, error) {
		if term.input == nil {
			data := make(chan []byte)
			term.input = &sharedInput{data: data}
			go readInput(in, data)
		}
		return term.streams(ctx)
	}
	return keyboard
}

func press(t *testing.T, keyboard io.Writer, keys string) {
	t.Helper()
	written := make(chan error, 1)
	go func() {
		_, err := keyboard.Write([]byte(keys))
		written <- err
	}()
	select {
	case err := <-written:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatalf("the shell stopped reading the keyboard: %q not read after 5 s", keys)
	}
}

func (h *shellHarness) use(term *terminal) {
	h.session.streams, h.session.relayInput, h.session.inputDropper, h.session.closeConsole = term.streams, term.relayInput, term.inputDropper, term.close
}

func noIssueError(int) error { return nil }

func forbidden() error {
	return &streamhttp.UpgradeFailureError{Cause: apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "app-0", errors.New("not pinned"))}
}

func TestDirectShellNewCredentialPerConnection(t *testing.T) {
	h := newShellHarness(t, noIssueError, func(h *shellHarness, _ context.Context, n int, _ streams) error {
		if n == 1 {
			h.clock.advance(stableConnection)
			return errors.New("connection reset by peer")
		}
		return nil
	})

	h.run()

	assert.Equal(t, 2, h.issues)
	assert.Equal(t, []string{"token-1", "token-2"}, h.tokens)
	assert.Equal(t, []time.Duration{time.Second}, h.clock.sleeps)
	assert.Equal(t, "Direct shell connection lost: reconnecting.\n", h.out.String())
	assert.Zero(t, h.relays)
}

func TestDirectShellResetsBackoffOnlyAfterThirtySeconds(t *testing.T) {
	lasted := []time.Duration{stableConnection, 5 * time.Second, 5 * time.Second, stableConnection, 5 * time.Second}
	h := newShellHarness(t, noIssueError, func(h *shellHarness, _ context.Context, n int, _ streams) error {
		if n > len(lasted) {
			return nil
		}
		h.clock.advance(lasted[n-1])
		return errors.New("connection reset by peer")
	})

	h.run()

	assert.Equal(t, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, time.Second, 2 * time.Second}, h.clock.sleeps)
	assert.Equal(t, 6, h.issues)
	assert.Zero(t, h.relays)

	h = newShellHarness(t, noIssueError, func(h *shellHarness, _ context.Context, _ int, _ streams) error {
		h.clock.advance(stableConnection - time.Second)
		return errors.New("connection reset by peer")
	})

	h.run()

	assert.Equal(t, 3, h.issues)
	assert.Equal(t, 1, h.relays)
	assert.Contains(t, h.out.String(), "Direct access unavailable (stream_failed): using the Qovery relay.")
}

func TestDirectShellRemoteExitEndsRun(t *testing.T) {
	h := newShellHarness(t, noIssueError, func(*shellHarness, context.Context, int, streams) error {
		return utilexec.CodeExitError{Err: errors.New("command terminated with exit code 2"), Code: 2}
	})

	h.run()

	assert.Equal(t, 1, h.issues)
	assert.Zero(t, h.relays)
	assert.Empty(t, h.out.String())
	assert.Equal(t, 2, h.exitCode, "the remote command's exit code")
}

func TestDirectShellExitCodes(t *testing.T) {
	cases := map[string]struct {
		issue func(int) error
		exec  func(*shellHarness, context.Context, int, streams) error
		code  int
	}{
		"remote success": {noIssueError, func(*shellHarness, context.Context, int, streams) error { return nil }, 0},
		"refusal":        {func(int) error { return errRefused }, nil, 1},
		"command failed": {noIssueError, func(_ *shellHarness, _ context.Context, _ int, st streams) error {
			st.upgraded()
			return errors.New("command not found")
		}, 1},
		"fell back to the relay": {func(int) error { return &fallbackError{reason: "flag_off"} }, nil, 0},
	}
	for name, c := range cases {
		h := newShellHarness(t, c.issue, c.exec)

		h.run()

		assert.Equal(t, c.code, h.exitCode, name)
	}
}

func TestDirectShellBackoffSequence(t *testing.T) {
	want := []time.Duration{1, 2, 4, 8, 16, 30, 30}
	for attempt, step := range want {
		assert.Equal(t, step*time.Second, backoff(attempt, 0))
		assert.Equal(t, step*time.Second*6/5, backoff(attempt, 1))
	}

	h := newShellHarness(t, func(n int) error {
		if n == 1 {
			return nil
		}
		return &fallbackError{reason: "agent_timeout", retry: true}
	}, func(h *shellHarness, _ context.Context, _ int, _ streams) error {
		h.clock.advance(stableConnection)
		return errors.New("connection reset by peer")
	})
	h.session.jitter = func() float64 { return 0.5 }

	h.run()

	assert.Equal(t, []time.Duration{1100 * time.Millisecond, 2200 * time.Millisecond, 4400 * time.Millisecond}, h.clock.sleeps)
	assert.Equal(t, 4, h.issues)
	assert.Equal(t, 1, h.relays)
}

func TestDirectShellExpiredCredentialsBackOffThenRelay(t *testing.T) {
	h := newShellHarness(t, noIssueError, func(h *shellHarness, _ context.Context, _ int, _ streams) error {
		h.clock.advance(stableConnection)
		h.lifetime = -time.Second
		return errors.New("connection reset by peer")
	})

	h.run()

	assert.Equal(t, 4, h.issues, "one stable connection, then three credentials expired on arrival")
	assert.Equal(t, []string{"token-1"}, h.tokens, "an expired credential never connects")
	assert.Equal(t, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}, h.clock.sleeps)
	assert.Equal(t, 1, h.relays)
	assert.Contains(t, h.out.String(), "Direct access unavailable (credential_expired): using the Qovery relay.")
}

func TestDirectShellHandsUnsentInputToTheRelay(t *testing.T) {
	h := newShellHarness(t, func(n int) error {
		if n > 1 {
			return &fallbackError{reason: "flag_off"}
		}
		return nil
	}, func(_ *shellHarness, _ context.Context, _ int, st streams) error {
		sent := make([]byte, len("echo one"))
		_, err := io.ReadFull(st.stdin, sent)
		require.NoError(t, err)
		return errors.New("connection reset by peer")
	})
	h.pipedTerminal("echo one\necho two\n")

	h.run()

	require.Equal(t, 1, h.relays)
	require.NotNil(t, h.relayStdin)
	rest, err := io.ReadAll(h.relayStdin)
	require.NoError(t, err)
	assert.Equal(t, "\necho two\n", string(rest), "the relay reads on from where the direct path stopped")
}

func TestDirectShellStopKeysEndTheBackoffWait(t *testing.T) {
	for name, key := range map[string]string{"Ctrl+C": "\x03", "Ctrl+D": "\x04"} {
		t.Run(name, func(t *testing.T) {
			h := newShellHarness(t, noIssueError, func(*shellHarness, context.Context, int, streams) error {
				return errors.New("connection reset by peer")
			})
			keyboard := h.rawTerminal()
			h.session.clock.sleep = func(ctx context.Context, _ time.Duration) bool {
				_, err := keyboard.Write([]byte(key))
				assert.NoError(t, err)
				select {
				case <-ctx.Done():
				case <-time.After(time.Second):
					assert.Fail(t, "the wait goes on 1 s after the key")
				}
				return false
			}

			h.run()

			assert.Equal(t, 1, h.issues)
			assert.Zero(t, h.relays)
			assert.Zero(t, h.exitCode)
			assert.Contains(t, h.out.String(), "Shell exited, not reconnecting.\n")
		})
	}
}

func TestDirectShellDropsKeysTypedDuringTheBackoffWait(t *testing.T) {
	received := make([]byte, len("live"))
	var keyboard *io.PipeWriter
	h := newShellHarness(t, noIssueError, func(_ *shellHarness, _ context.Context, n int, st streams) error {
		if n == 1 {
			return errors.New("connection reset by peer")
		}
		st.upgraded()
		go func() { _, _ = keyboard.Write([]byte("live")) }()
		_, err := io.ReadFull(st.stdin, received)
		return err
	})
	keyboard = h.rawTerminal()
	h.session.clock.sleep = func(context.Context, time.Duration) bool {
		press(t, keyboard, "typed while down")
		// An empty write returns once the previous keys were taken.
		press(t, keyboard, "")
		return true
	}

	h.run()

	assert.Equal(t, 2, h.issues)
	assert.Equal(t, "live", string(received))
	assert.Zero(t, h.relays)
}

func TestDirectShellStopKeysEndTheDial(t *testing.T) {
	terminals := map[string]func(*shellHarness) *io.PipeWriter{
		"raw before the connection":    (*shellHarness).rawTerminal,
		"turning raw on the first one": (*shellHarness).turningRawTerminal,
	}
	for name, key := range map[string]string{"Ctrl+C": "\x03", "Ctrl+D": "\x04"} {
		for terminalName, newTerminal := range terminals {
			t.Run(name+", terminal "+terminalName, func(t *testing.T) {
				var keyboard *io.PipeWriter
				h := newShellHarness(t, noIssueError, func(_ *shellHarness, ctx context.Context, _ int, _ streams) error {
					go func() { _, _ = keyboard.Write([]byte(key)) }()
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(time.Second):
						return errors.New("the dial goes on 1 s after the key")
					}
				})
				keyboard = newTerminal(h)

				h.run()

				assert.Equal(t, 1, h.issues)
				assert.Empty(t, h.clock.sleeps, "no backoff wait")
				assert.Zero(t, h.relays)
				assert.Zero(t, h.exitCode)
				assert.Equal(t, "Shell exited, not reconnecting.\n", h.out.String())
			})
		}
	}
}

func TestDirectShellDropsKeysTypedDuringTheDial(t *testing.T) {
	received := make([]byte, len("live"))
	var keyboard *io.PipeWriter
	h := newShellHarness(t, noIssueError, func(_ *shellHarness, _ context.Context, _ int, st streams) error {
		press(t, keyboard, "typed while dialing")
		press(t, keyboard, "")
		st.upgraded()
		go func() { _, _ = keyboard.Write([]byte("live")) }()
		_, err := io.ReadFull(st.stdin, received)
		return err
	})
	keyboard = h.rawTerminal()

	h.run()

	assert.Equal(t, "live", string(received))
	assert.Equal(t, 1, h.issues)
	assert.Empty(t, h.out.String())
}

func TestDirectShellSendsStopKeysToALiveSession(t *testing.T) {
	received := make([]byte, 2)
	var keyboard *io.PipeWriter
	h := newShellHarness(t, noIssueError, func(_ *shellHarness, _ context.Context, _ int, st streams) error {
		st.upgraded()
		go func() { _, _ = keyboard.Write([]byte("\x03\x04")) }()
		_, err := io.ReadFull(st.stdin, received)
		return err
	})
	keyboard = h.rawTerminal()

	h.run()

	assert.Equal(t, "\x03\x04", string(received))
	assert.Equal(t, 1, h.issues)
	assert.Empty(t, h.out.String())
}

func TestDirectShellKeepsPipedInputAcrossTheBackoffWait(t *testing.T) {
	received := ""
	h := newShellHarness(t, noIssueError, func(_ *shellHarness, _ context.Context, n int, st streams) error {
		if n == 1 {
			return errors.New("connection reset by peer")
		}
		all, err := io.ReadAll(st.stdin)
		received = string(all)
		return err
	})
	h.pipedTerminal("echo \x03\n")

	h.run()

	assert.Equal(t, "echo \x03\n", received)
	assert.Zero(t, h.relays)
}

func TestDirectShellLeavesStdinToTheRelayWhenItNeverRead(t *testing.T) {
	h := newShellHarness(t, func(int) error { return &fallbackError{reason: "flag_off"} }, nil)
	h.pipedTerminal("echo one\n")

	h.run()

	assert.Equal(t, 1, h.relays)
	assert.Nil(t, h.relayStdin)
}

func TestDirectShellCommandFailureIsFinal(t *testing.T) {
	h := newShellHarness(t, noIssueError, func(_ *shellHarness, _ context.Context, _ int, st streams) error {
		st.upgraded()
		return errors.New(`failed to exec in container: exec: "bash": executable file not found in $PATH`)
	})

	h.run()

	assert.Equal(t, 1, h.issues)
	assert.Zero(t, h.relays)
	assert.Equal(t, "Direct shell failed: failed to exec in container: exec: \"bash\": executable file not found in $PATH\n", h.out.String())
}

func TestDirectShellLostConnectionIsNotACommandFailure(t *testing.T) {
	h := newShellHarness(t, noIssueError, func(_ *shellHarness, _ context.Context, n int, st streams) error {
		st.upgraded()
		if n == 1 {
			return fmt.Errorf("error reading from error stream: %w", io.ErrUnexpectedEOF)
		}
		return nil
	})

	h.run()

	assert.Equal(t, 2, h.issues)
	assert.Equal(t, "Direct access failed (stream_failed): retrying.\nerror reading from error stream: unexpected EOF\n", h.out.String())
}

func TestDirectShellShowsTheAPIServerError(t *testing.T) {
	notFound := &streamhttp.UpgradeFailureError{Cause: apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, "app-0")}
	h := newShellHarness(t, noIssueError, func(_ *shellHarness, _ context.Context, n int, _ streams) error {
		if n == 1 {
			return notFound
		}
		return nil
	})

	h.run()

	assert.Equal(t, "Direct access failed (stream_failed): retrying.\nunable to upgrade streaming request: pods \"app-0\" not found\n", h.out.String())
}

func TestExecInPodNeverFollowsARedirect(t *testing.T) {
	var paths []string
	apiServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		if r.Header.Get("Upgrade") == "websocket" {
			http.Error(w, "websocket not served", http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	defer apiServer.Close()
	cred := credentialFor(t, apiServer.URL, apiServer)
	cred.Namespace, cred.PodName = "z-env", "app-0"

	err := execInPod(context.Background(), cred, []string{"sh"}, streams{stdin: strings.NewReader(""), stdout: io.Discard, tty: true})

	assert.Error(t, err)
	assert.Equal(t, []string{"GET /api/v1/namespaces/z-env/pods/app-0/exec", "POST /api/v1/namespaces/z-env/pods/app-0/exec"}, paths)
}

func TestUpgradeWatcherSeesOnlyASwitch(t *testing.T) {
	for status, want := range map[int]bool{http.StatusSwitchingProtocols: true, http.StatusForbidden: false} {
		upgraded := false
		rt := roundTripper(func(*http.Request) (*http.Response, error) { return &http.Response{StatusCode: status}, nil })

		_, err := upgradeWatcher{rt: rt, upgraded: func() { upgraded = true }}.RoundTrip(&http.Request{})

		require.NoError(t, err)
		assert.Equal(t, want, upgraded, status)
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDirectShellNeverRunsACommandTwice(t *testing.T) {
	ended := map[string]func(h *shellHarness, ctx context.Context) error{
		"lost": func(*shellHarness, context.Context) error {
			return fmt.Errorf("error reading from error stream: %w", io.ErrUnexpectedEOF)
		},
		"expired": func(h *shellHarness, ctx context.Context) error {
			h.clock.timers[len(h.clock.timers)-1].fire()
			<-ctx.Done()
			return nil
		},
	}
	want := map[string]string{
		"lost":    "Direct shell connection lost: the command is not run again.\nerror reading from error stream: unexpected EOF\n",
		"expired": "Direct access credential expired: the command was stopped and is not run again.\n",
	}
	for name, end := range ended {
		h := newShellHarness(t, noIssueError, func(h *shellHarness, ctx context.Context, _ int, st streams) error {
			st.upgraded()
			return end(h, ctx)
		})
		h.session.streams = func(context.Context) (streams, error) {
			return streams{stdin: strings.NewReader(""), stdout: io.Discard}, nil
		}

		h.run()

		assert.Equal(t, 1, h.issues, name)
		assert.Zero(t, h.relays, name)
		assert.Equal(t, want[name], h.out.String(), name)
		assert.Equal(t, 1, h.exitCode, name)
	}
}

func TestDirectShellRelayAfterThreeFailures(t *testing.T) {
	h := newShellHarness(t, func(int) error { return &fallbackError{reason: "agent_error", retry: true} }, nil)

	h.run()

	assert.Equal(t, 3, h.issues)
	assert.Equal(t, 1, h.relays)
	assert.True(t, h.closed)
	assert.Equal(t, "Direct access failed (agent_error): retrying.\n"+
		"Direct access failed (agent_error): retrying.\n"+
		"Direct access unavailable (agent_error): using the Qovery relay.\n", h.out.String())
}

func TestDirectShellImmediateRelay(t *testing.T) {
	for _, reason := range []string{reasonRouteAbsent, reasonRateLimited, reasonAPIUnreachable, "flag_off", "a_reason_of_tomorrow"} {
		h := newShellHarness(t, func(int) error { return &fallbackError{reason: reason, message: "Ask your admin."} }, nil)

		h.run()

		assert.Equal(t, 1, h.issues, reason)
		assert.Equal(t, 1, h.relays, reason)
		assert.Empty(t, h.clock.sleeps, reason)
		assert.Equal(t, "Direct access unavailable ("+reason+"): using the Qovery relay.\nAsk your admin.\n", h.out.String())
	}
}

func TestDirectShellRefusalEndsWithoutRelay(t *testing.T) {
	h := newShellHarness(t, func(int) error { return errRefused }, nil)

	h.run()

	assert.Zero(t, h.relays)
	assert.Equal(t, "Shell connection rejected: check your permissions or run 'qovery auth'\n", h.out.String())
}

func TestDirectShellPinDenialRetriedForThreeSeconds(t *testing.T) {
	h := newShellHarness(t, noIssueError, func(h *shellHarness, _ context.Context, _ int, _ streams) error {
		if h.clock.elapsed() < time.Second {
			return forbidden()
		}
		return nil
	})

	h.run()

	assert.Equal(t, 1, h.issues)
	assert.Equal(t, []time.Duration{0, 250 * time.Millisecond, 500 * time.Millisecond, 750 * time.Millisecond, time.Second}, h.execAt)
	assert.Zero(t, h.relays)

	h = newShellHarness(t, noIssueError, func(*shellHarness, context.Context, int, streams) error { return forbidden() })

	h.run()

	assert.Equal(t, 3, h.issues)
	assert.Equal(t, 1, h.relays)
	assert.Contains(t, h.out.String(), "Direct access unavailable (pin_denied): using the Qovery relay.")
	firstCredential := 0
	for _, token := range h.tokens {
		if token == "token-1" {
			firstCredential++
		}
	}
	assert.Equal(t, 13, firstCredential, "denials from 0 s to 3 s, every 250 ms")
}

func TestDirectShellWarnsAndClosesAtExpiry(t *testing.T) {
	h := newShellHarness(t, noIssueError, func(h *shellHarness, ctx context.Context, n int, _ streams) error {
		if n > 1 {
			return nil
		}
		require.Len(t, h.clock.timers, 2)
		assert.Equal(t, 55*time.Minute, h.clock.timers[0].after)
		assert.Equal(t, time.Hour, h.clock.timers[1].after)
		h.clock.timers[0].fire()
		h.clock.timers[1].fire()
		<-ctx.Done()
		return nil
	})

	h.run()

	assert.Equal(t, 2, h.issues)
	assert.Empty(t, h.clock.sleeps)
	assert.Equal(t, "Direct access credential expires in 5 minutes: this shell closes at 11:00:00.\n"+
		"Direct access credential expired: reconnecting with a new one.\n", h.out.String())
}

func TestDirectShellEphemeralUsesRelay(t *testing.T) {
	relays := 0
	stderr := captureStderr(t, func() {
		ExecShellDirect(&pkg.ShellRequest{EphemeralMode: "clone"}, func(stdin io.Reader) {
			relays++
			assert.Nil(t, stdin)
		})
	})

	assert.Equal(t, 1, relays)
	assert.Equal(t, "Direct access unavailable (ephemeral): using the Qovery relay.", stderr)
}

func captureStderr(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	stderr := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = stderr }()
	f()
	require.NoError(t, w.Close())
	out, err := io.ReadAll(r)
	require.NoError(t, err)
	return strings.TrimSpace(string(out))
}

func TestExecInPodSendsCredentialAndKeepsForbiddenTyped(t *testing.T) {
	var requests []*http.Request
	apiServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"This credential is not pinned to this pod.","reason":"Forbidden","code":403}`))
	}))
	defer apiServer.Close()
	cred := credentialFor(t, apiServer.URL, apiServer)
	cred.Namespace, cred.PodName, cred.ContainerName = "z-env", "app-0", "app"

	err := execInPod(context.Background(), cred, []string{"sh"}, streams{stdin: strings.NewReader(""), stdout: io.Discard, tty: true})

	assert.True(t, isForbidden(err), "%v", err)
	require.Len(t, requests, 1, "no SPDY retry after a 403")
	assert.Equal(t, http.MethodGet, requests[0].Method)
	assert.Equal(t, "/api/v1/namespaces/z-env/pods/app-0/exec", requests[0].URL.Path)
	assert.Equal(t, "command=sh&container=app&stdin=true&stdout=true&tty=true", requests[0].URL.RawQuery)
	assert.Equal(t, "Bearer "+testToken, requests[0].Header.Get("Authorization"))
}
