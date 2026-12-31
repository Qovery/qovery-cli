package pkg

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	log "github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testRetryDelay = 10 * time.Millisecond
	prompt         = "$ "
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func captureLogs(t *testing.T) *syncBuffer {
	t.Helper()
	logs := &syncBuffer{}
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return logs
}

type runningShell struct {
	t       *testing.T
	logs    *syncBuffer
	out     *syncBuffer
	signals chan os.Signal
	// typed is the terminal's keyboard; nil when stdin is piped.
	typed *io.PipeWriter
	ended chan struct{}
}

func startShell(t *testing.T, dial shellDialer, delay time.Duration, piped io.Reader) *runningShell {
	t.Helper()
	return startRelay(t, shellRelay{dial: dial, reconnectDelay: delay}, piped)
}

// startRelay runs relay with its input, output and signals wired to the returned shell.
func startRelay(t *testing.T, relay shellRelay, piped io.Reader) *runningShell {
	t.Helper()
	s := &runningShell{t: t, logs: captureLogs(t), out: &syncBuffer{}, signals: make(chan os.Signal, 1), ended: make(chan struct{})}
	relay.in, relay.out, relay.signals = piped, s.out, s.signals
	if piped == nil {
		var in *io.PipeReader
		in, s.typed = io.Pipe()
		relay.in, relay.interactive = in, true
	}
	go func() {
		defer close(s.ended)
		relay.run()
	}()
	return s
}

func (s *runningShell) press(keys string) {
	s.t.Helper()
	written := make(chan error, 1)
	go func() {
		_, err := s.typed.Write([]byte(keys))
		written <- err
	}()
	select {
	case err := <-written:
		require.NoError(s.t, err)
	case <-time.After(5 * time.Second):
		s.t.Fatalf("the shell stopped reading the keyboard: %q not read after 5 s", keys)
	}
}

// waitUntilRead returns once the shell handled every key pressed so far and reads the keyboard again.
func (s *runningShell) waitUntilRead() {
	s.t.Helper()
	s.press("")
}

func (s *runningShell) waitForLog(text string) {
	s.t.Helper()
	require.Eventually(s.t, func() bool { return strings.Contains(s.logs.String(), text) }, 5*time.Second, time.Millisecond, text)
}

func (s *runningShell) waitForPrompts(count int) {
	s.t.Helper()
	require.Eventually(s.t, func() bool { return strings.Count(s.out.String(), prompt) == count }, 5*time.Second, time.Millisecond)
}

func (s *runningShell) requireEnded() {
	s.t.Helper()
	select {
	case <-s.ended:
	case <-time.After(time.Second):
		require.Fail(s.t, "the shell is still running after 1 s", s.logs.String())
	}
	assert.Contains(s.t, s.logs.String(), "Shell exited, not reconnecting.")
}

func failingDial(context.Context) (*websocket.Conn, *http.Response, error) {
	return nil, nil, errors.New("connection refused")
}

// shellServer runs handle on each connection, numbered from 1, after sending the prompt.
func shellServer(t *testing.T, handle func(n int, conn *websocket.Conn)) shellDialer {
	t.Helper()
	var connections atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{}
		conn, err := upgrader.Upgrade(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		defer func() { _ = conn.Close() }()
		assert.NoError(t, conn.WriteMessage(websocket.BinaryMessage, []byte(prompt)))
		handle(int(connections.Add(1)), conn)
	}))
	t.Cleanup(server.Close)
	return func(ctx context.Context) (*websocket.Conn, *http.Response, error) {
		return websocket.DefaultDialer.DialContext(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	}
}

// pipeListener serves connections made with its dial over net.Pipe: no local port to open.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr {
	return &net.UnixAddr{Name: "pipe", Net: "pipe"}
}

func (l *pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

// silentServer runs handle on each connection, numbered from 1, over an in-memory transport. Unlike shellServer, it
// sends no prompt first.
func silentServer(t *testing.T, handle func(n int, conn *websocket.Conn)) shellDialer {
	t.Helper()
	listener := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	var connections atomic.Int32
	server := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upgrader := websocket.Upgrader{}
			conn, err := upgrader.Upgrade(w, r, nil)
			if !assert.NoError(t, err) {
				return
			}
			defer func() { _ = conn.Close() }()
			handle(int(connections.Add(1)), conn)
		}),
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	dialer := &websocket.Dialer{NetDialContext: listener.dial}
	return func(ctx context.Context) (*websocket.Conn, *http.Response, error) {
		return dialer.DialContext(ctx, "ws://pipe/", nil)
	}
}

func countDials(dials *atomic.Int32, dial shellDialer) shellDialer {
	return func(ctx context.Context) (*websocket.Conn, *http.Response, error) {
		dials.Add(1)
		return dial(ctx)
	}
}

// recordedWaits stands in for the timer between two attempts: it records each wait and returns at once.
type recordedWaits struct {
	mu    sync.Mutex
	waits []time.Duration
}

func (w *recordedWaits) sleep(_ context.Context, d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.waits = append(w.waits, d)
}

func (w *recordedWaits) all() []time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]time.Duration(nil), w.waits...)
}

func closeWith(conn *websocket.Conn, code int) {
	closeWithReason(conn, code, "")
}

func closeWithReason(conn *websocket.Conn, code int, reason string) {
	_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second))
	_, _, _ = conn.ReadMessage()
}

func receive(t *testing.T, conn *websocket.Conn) string {
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, msg, err := conn.ReadMessage()
	assert.NoError(t, err)
	return string(msg)
}

func TestExecShellStopKeysEndTheRetries(t *testing.T) {
	for name, key := range map[string]string{"Ctrl+C": "\x03", "Ctrl+D": "\x04", "Ctrl+C after other keys": "ls\x03"} {
		t.Run(name+" while waiting to retry", func(t *testing.T) {
			s := startShell(t, failingDial, time.Hour, nil)
			s.waitForLog("WebSocket connection failed: connection refused")

			s.press(key)

			s.requireEnded()
		})
		t.Run(name+" while dialing", func(t *testing.T) {
			dialing, release := make(chan struct{}), make(chan struct{})
			t.Cleanup(func() { close(release) })
			s := startShell(t, func(context.Context) (*websocket.Conn, *http.Response, error) {
				close(dialing)
				<-release
				return nil, nil, errors.New("too late")
			}, time.Hour, nil)
			<-dialing

			s.press(key)

			s.requireEnded()
		})
	}
}

func TestExecShellSignalsEndTheRetries(t *testing.T) {
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		for name, piped := range map[string]io.Reader{"terminal": nil, "piped": strings.NewReader("ls\n")} {
			t.Run(sig.String()+" "+name, func(t *testing.T) {
				s := startShell(t, failingDial, time.Hour, piped)
				s.waitForLog("WebSocket connection failed: connection refused")

				s.signals <- sig

				s.requireEnded()
			})
		}
	}
}

func TestExecShellEndsWithoutAKeyPress(t *testing.T) {
	for name, code := range map[string]int{
		"rejected":        websocket.ClosePolicyViolation,
		"invalid payload": websocket.CloseInvalidFramePayloadData,
		"remote exit":     websocket.CloseNormalClosure,
	} {
		t.Run(name, func(t *testing.T) {
			dial := shellServer(t, func(_ int, conn *websocket.Conn) { closeWith(conn, code) })

			s := startShell(t, dial, time.Hour, nil)

			s.waitForPrompts(1)
			s.requireEnded()
		})
	}
}

func TestExecShellDropsKeysTypedWhileDisconnected(t *testing.T) {
	received := make(chan string, 1)
	serverDial := shellServer(t, func(_ int, conn *websocket.Conn) {
		received <- receive(t, conn)
		closeWith(conn, websocket.CloseNormalClosure)
	})
	var up atomic.Bool
	s := startShell(t, func(ctx context.Context) (*websocket.Conn, *http.Response, error) {
		if !up.Load() {
			return failingDial(ctx)
		}
		return serverDial(ctx)
	}, testRetryDelay, nil)
	s.waitForLog("WebSocket connection failed: connection refused")

	s.press("rm -rf typed-while-down\r")
	s.waitUntilRead()
	up.Store(true)
	s.waitForPrompts(1)
	s.press("live")

	assert.Equal(t, "live", <-received)
	s.requireEnded()
}

func TestExecShellDropsAHeldEscapeOfTheLastSession(t *testing.T) {
	escapeTyped, received := make(chan struct{}), make(chan string, 1)
	s := startShell(t, shellServer(t, func(n int, conn *websocket.Conn) {
		if n == 1 {
			<-escapeTyped
			closeWith(conn, websocket.CloseInternalServerErr)
			return
		}
		received <- receive(t, conn)
		closeWith(conn, websocket.CloseNormalClosure)
	}), testRetryDelay, nil)
	s.waitForPrompts(1)

	s.press("\x1b")
	s.waitUntilRead()
	close(escapeTyped)
	s.waitForPrompts(2)
	s.press("live")

	assert.Equal(t, "live", <-received)
	s.requireEnded()
}

func TestExecShellSendsStopKeysToALiveSession(t *testing.T) {
	received := make(chan string, 3)
	s := startShell(t, shellServer(t, func(_ int, conn *websocket.Conn) {
		for range 3 {
			received <- receive(t, conn)
		}
		closeWith(conn, websocket.CloseNormalClosure)
	}), testRetryDelay, nil)
	s.waitForPrompts(1)

	for _, keys := range []string{"\x03", "\x04", "still open"} {
		s.press(keys)
		assert.Equal(t, keys, <-received)
	}

	s.requireEnded()
	assert.Equal(t, 1, strings.Count(s.logs.String(), "Attempting to (re)connect"))
}

func TestExecShellKeepsPipedInputUntilConnected(t *testing.T) {
	received := make(chan string, 2)
	serverDial := shellServer(t, func(_ int, conn *websocket.Conn) {
		for range 2 {
			received <- receive(t, conn)
		}
		closeWith(conn, websocket.CloseNormalClosure)
	})
	attempts := 0
	s := startShell(t, func(ctx context.Context) (*websocket.Conn, *http.Response, error) {
		attempts++
		if attempts < 3 {
			return failingDial(ctx)
		}
		return serverDial(ctx)
	}, testRetryDelay, strings.NewReader("echo \x03\n"))

	assert.Equal(t, "echo \x03\n", <-received, "a piped Ctrl+C byte is data, not a key")
	assert.Equal(t, "\x04", <-received)
	s.requireEnded()
}

func TestExecShellSaysHowToStopTheRetries(t *testing.T) {
	const hint = "Retrying in 5 seconds, press Ctrl+C to stop."
	for name, dial := range map[string]shellDialer{
		"dial failed":     failingDial,
		"connection lost": shellServer(t, func(_ int, conn *websocket.Conn) { closeWith(conn, websocket.CloseInternalServerErr) }),
	} {
		t.Run(name, func(t *testing.T) {
			s := startShell(t, dial, ReconnectDelay, nil)
			s.waitForLog(hint)

			s.press("\x03")

			s.requireEnded()
		})
	}
}

var backoff = []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, time.Minute, time.Minute, time.Minute}

func TestShellRelayBacksOffThenGivesUp(t *testing.T) {
	for name, attempt := range map[string]struct {
		dial   shellDialer
		reason string
	}{
		"dial failed": {failingDial, "connection refused"},
		"closed before any output": {
			silentServer(t, func(_ int, conn *websocket.Conn) { closeWith(conn, websocket.CloseInternalServerErr) }),
			"websocket: close 1011 (internal server error)",
		},
		"agent timed out": {
			silentServer(t, func(_ int, conn *websocket.Conn) {
				closeWithReason(conn, websocket.CloseInternalServerErr, "Deadline of 90s exceeded for receiving agent response")
			}),
			"websocket: close 1011 (internal server error): Deadline of 90s exceeded for receiving agent response",
		},
	} {
		t.Run(name, func(t *testing.T) {
			waits := &recordedWaits{}
			var dials atomic.Int32

			s := startRelay(t, shellRelay{dial: countDials(&dials, attempt.dial), reconnectDelay: ReconnectDelay, sleep: waits.sleep}, nil)

			s.requireEnded()
			assert.Equal(t, backoff, waits.all())
			assert.EqualValues(t, MaxFailedAttempts, dials.Load())
			assert.Equal(t, 1, strings.Count(s.logs.String(), "level=error msg=\"Shell connection failed 8 times in a row"))
			assert.Contains(t, s.logs.String(), "Shell connection failed 8 times in a row, last error: "+attempt.reason+". Run the command again.")
			for _, wait := range []string{"5", "10", "20", "40", "60"} {
				assert.Contains(t, s.logs.String(), "Retrying in "+wait+" seconds, press Ctrl+C to stop.")
			}
		})
	}
}

func TestShellRelayOutputResetsTheBackoff(t *testing.T) {
	serverDial := silentServer(t, func(_ int, conn *websocket.Conn) {
		assert.NoError(t, conn.WriteMessage(websocket.BinaryMessage, []byte(prompt)))
		closeWith(conn, websocket.CloseInternalServerErr)
	})
	var dials atomic.Int32
	waits := &recordedWaits{}

	s := startRelay(t, shellRelay{
		dial: func(ctx context.Context) (*websocket.Conn, *http.Response, error) {
			if dials.Add(1) == 4 {
				return serverDial(ctx)
			}
			return failingDial(ctx)
		},
		reconnectDelay: ReconnectDelay,
		sleep:          waits.sleep,
	}, nil)

	s.requireEnded()
	assert.Equal(t, append(append([]time.Duration{}, backoff[:3]...), append([]time.Duration{5 * time.Second}, backoff...)...), waits.all())
	assert.EqualValues(t, 3+1+MaxFailedAttempts, dials.Load())
	assert.Equal(t, 1, strings.Count(s.out.String(), prompt))
}

func TestShellRelayStopsAtOnceOnARefusal(t *testing.T) {
	for name, code := range map[string]int{
		"1007 invalid payload":  websocket.CloseInvalidFramePayloadData,
		"1008 policy violation": websocket.ClosePolicyViolation,
	} {
		t.Run(name, func(t *testing.T) {
			waits := &recordedWaits{}
			var dials atomic.Int32
			dial := silentServer(t, func(_ int, conn *websocket.Conn) { closeWith(conn, code) })

			s := startRelay(t, shellRelay{dial: countDials(&dials, dial), reconnectDelay: ReconnectDelay, sleep: waits.sleep}, nil)

			s.requireEnded()
			assert.Empty(t, waits.all())
			assert.EqualValues(t, 1, dials.Load())
			assert.Contains(t, s.logs.String(), "rejected: check your permissions or run 'qovery auth'")
			assert.NotContains(t, s.logs.String(), "Retrying in")
			assert.NotContains(t, s.logs.String(), "times in a row")
		})
	}
}

func TestRetryDelayDoublesUpToTwelveTimesTheFirst(t *testing.T) {
	var waits []time.Duration
	for failures := 1; failures < MaxFailedAttempts; failures++ {
		waits = append(waits, retryDelay(ReconnectDelay, failures))
	}
	assert.Equal(t, backoff, waits)
	assert.Equal(t, 120*time.Millisecond, retryDelay(10*time.Millisecond, 7))
}

func TestRetryDelaySaturatesInsteadOfOverflowing(t *testing.T) {
	for failures := 1; failures < MaxFailedAttempts; failures++ {
		assert.Equal(t, time.Duration(math.MaxInt64), retryDelay(time.Duration(math.MaxInt64), failures))
	}
	assert.Equal(t, time.Duration(math.MaxInt64), retryDelay(time.Duration(math.MaxInt64)/3, 7))
}

func TestFirstReconnectDelay(t *testing.T) {
	for value, want := range map[string]time.Duration{
		"":         ReconnectDelay,
		"10ms":     10 * time.Millisecond,
		"2s":       2 * time.Second,
		"1m":       MaxReconnectDelay,
		"61s":      ReconnectDelay,
		"2000000h": ReconnectDelay,
		"0":        ReconnectDelay,
		"-1s":      ReconnectDelay,
		"seven":    ReconnectDelay,
	} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("QOVERY_SHELL_RECONNECT_DELAY", value)
			assert.Equal(t, want, firstReconnectDelay())
		})
	}
}

func externalRequestID(t *testing.T, target relayTarget) string {
	t.Helper()
	raw, err := target.url()
	require.NoError(t, err)
	parsed, err := url.Parse(raw)
	require.NoError(t, err)
	return parsed.Query().Get("external_request_id")
}

func TestRelayTargetTagsEveryDialOfARunWithOneID(t *testing.T) {
	t.Setenv("QOVERY_WS_URL", "wss://ws.example.com")
	for name, req := range map[string]interface{}{
		"shell": &ShellRequest{ServiceID: "svc-1", Command: []string{"sh"}},
		"debug pod": &struct {
			ClusterID string `url:"cluster"`
		}{ClusterID: "cluster-1"},
	} {
		t.Run(name, func(t *testing.T) {
			run := newRelayTarget(req, "/shell/exec")

			id := externalRequestID(t, run)

			parsed, err := uuid.Parse(id)
			require.NoError(t, err, "external_request_id %q", id)
			assert.Equal(t, uuid.Version(4), parsed.Version())
			assert.Equal(t, id, externalRequestID(t, run), "every dial of a run")
			assert.NotEqual(t, id, externalRequestID(t, newRelayTarget(req, "/shell/exec")), "a new run")
		})
	}
}

func TestRelayTargetKeepsTheRequest(t *testing.T) {
	t.Setenv("QOVERY_WS_URL", "wss://ws.example.com")
	target := relayTarget{req: &ShellRequest{ServiceID: "svc-1", Command: []string{"sh", "-c"}, TtyWidth: 80}, path: "/shell/exec", sessionID: "id-1"}

	raw, err := target.url()

	require.NoError(t, err)
	assert.Equal(t, "wss://ws.example.com/shell/exec?cluster=&command[0]=sh&command[1]=-c&environment=&external_request_id=id-1&organization=&project=&service=svc-1&tty_height=0&tty_width=80", raw)
}

func TestReadUserConsoleNeverHandsAnEndedSessionsKeysToTheNext(t *testing.T) {
	captureLogs(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	in, keyboard := io.Pipe()
	t.Cleanup(func() { _ = keyboard.Close() })
	var open atomic.Pointer[openSession]
	var normalExit atomic.Bool
	ended := &openSession{input: make(chan []byte), ended: make(chan struct{})}
	close(ended.ended)
	open.Store(ended)
	next := &openSession{input: make(chan []byte), ended: make(chan struct{})}
	received := make(chan string, 1)
	go func() { received <- string(<-next.input) }()
	s := &runningShell{t: t, typed: keyboard}
	go readUserConsole(ctx, cancel, cancel, in, true, make(chan []byte), &open, &normalExit)

	s.press("read for the ended session")
	s.waitUntilRead()
	open.Store(next)
	s.press("live")

	select {
	case keys := <-received:
		assert.Equal(t, "live", keys)
	case <-time.After(5 * time.Second):
		t.Fatal("the next session got no keys after 5 s")
	}
}
