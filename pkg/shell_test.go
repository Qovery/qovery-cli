package pkg

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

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
	s := &runningShell{t: t, logs: captureLogs(t), out: &syncBuffer{}, signals: make(chan os.Signal, 1), ended: make(chan struct{})}
	relay := shellRelay{dial: dial, reconnectDelay: delay, in: piped, out: s.out, signals: s.signals}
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

func closeWith(conn *websocket.Conn, code int) {
	_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, ""), time.Now().Add(time.Second))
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
