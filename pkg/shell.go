package pkg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/appscode/go-querystring/query"
	"github.com/containerd/console"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/qovery/qovery-cli/utils"
	log "github.com/sirupsen/logrus"
	"golang.org/x/term"
)

const StdinBufferSize = 4096

// ReconnectDelay is the first wait before a reconnect. Each failed attempt in a row doubles the next wait, up to
// MaxReconnectDelay.
const ReconnectDelay = 5 * time.Second
const MaxReconnectDelay = 60 * time.Second

// MaxFailedAttempts in a row end the shell: every attempt passes the gateway's permission check, and each check
// writes an audit entry.
const MaxFailedAttempts = 8

// ReconnectDelayEnv overrides ReconnectDelay with a Go duration up to MaxReconnectDelay, the later waits scaling
// with it.
const ReconnectDelayEnv = "QOVERY_SHELL_RECONNECT_DELAY"

const PingInterval = 30 * time.Second

// ReadTimeout must be > 2 × PingInterval so that a healthy connection always receives a pong
// before the deadline fires. The pong handler resets the deadline on every pong received.
const ReadTimeout = 75 * time.Second

type TerminalSize interface {
	SetTtySize(width uint16, height uint16)
}

type ShellRequest struct {
	ServiceID      utils.Id `url:"service"`
	EnvironmentID  utils.Id `url:"environment"`
	ProjectID      utils.Id `url:"project"`
	OrganizationID utils.Id `url:"organization"`
	ClusterID      utils.Id `url:"cluster"`
	PodName        string   `url:"pod_name,omitempty"`
	ContainerName  string   `url:"container_name,omitempty"`
	Command        []string `url:"command"`
	TtyWidth       uint16   `url:"tty_width"`
	TtyHeight      uint16   `url:"tty_height"`
	EphemeralMode  string   `url:"mode,omitempty"`
	CpuOverride    string   `url:"cpu_override,omitempty"`
	MemoryOverride string   `url:"memory_override,omitempty"`
}

func (s *ShellRequest) SetTtySize(width uint16, height uint16) {
	s.TtyWidth = width
	s.TtyHeight = height
}

func ExecShell(req TerminalSize, path string) {
	ExecShellFrom(req, path, nil)
}

// ExecShellFrom is ExecShell reading the user's input from input instead of the terminal, when it is not nil.
func ExecShellFrom(req TerminalSize, path string, input io.Reader) {
	signalChan := make(chan os.Signal, 1)
	signal.Notify(signalChan, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signalChan)

	// Allocate a PTY only when stdin is a real terminal. When piped (e.g.
	// `qovery shell --command ... < input` or invoked from automation),
	// containerd/console.Current() panics with "provided file is not a console".
	// In that case we behave like `kubectl exec -i`: pipe os.Stdin/os.Stdout
	// straight through and leave TtyWidth/TtyHeight at zero so the server
	// does not attempt to allocate a TTY on the remote side either.
	interactive := term.IsTerminal(int(os.Stdin.Fd()))

	var stdinReader io.Reader = os.Stdin
	var stdoutWriter io.Writer = os.Stdout

	if interactive {
		currentConsole := console.Current()
		defer func() {
			_ = currentConsole.Reset()
		}()

		if err := currentConsole.SetRaw(); err != nil {
			log.Fatal("error while setting up console", err)
		}

		winSize, err := currentConsole.Size()
		if err != nil {
			log.Fatal("Cannot get terminal size", err)
		}
		req.SetTtySize(winSize.Width, winSize.Height)

		stdinReader = currentConsole
		stdoutWriter = currentConsole
	}

	if input != nil {
		stdinReader = input
	}

	relay := shellRelay{
		dial:           newRelayTarget(req, path).dial,
		reconnectDelay: firstReconnectDelay(),
		interactive:    interactive,
		in:             stdinReader,
		out:            stdoutWriter,
		signals:        signalChan,
	}
	relay.run()
}

type shellDialer func(ctx context.Context) (*websocket.Conn, *http.Response, error)

type shellRelay struct {
	dial           shellDialer
	reconnectDelay time.Duration
	// sleep waits between two attempts until ctx ends; nil is a timer.
	sleep       func(ctx context.Context, d time.Duration)
	interactive bool
	in          io.Reader
	out         io.Writer
	signals     <-chan os.Signal
}

// openSession is a connection from its successful dial until it ends. In a terminal, input is its own: keys read for
// a session that ended can't reach the next one.
type openSession struct {
	input chan []byte
	ended chan struct{}
}

// run connects and reconnects until the shell exits or the user stops it. Its stdin reader may stay blocked in Read
// after it returns: nothing can interrupt it but the process exit.
func (r *shellRelay) run() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var userCancelled atomic.Bool
	var normalExit atomic.Bool
	var open atomic.Pointer[openSession]

	stop := func() {
		userCancelled.Store(true)
		cancel()
	}
	go func() {
		select {
		case <-r.signals:
			stop()
		case <-ctx.Done():
		}
	}()

	stdIn := make(chan []byte)
	go readUserConsole(ctx, cancel, stop, r.in, r.interactive, stdIn, &open, &normalExit)

	failures := 0
	retryAfterFailure := func(reason string) {
		failures++
		if failures >= MaxFailedAttempts {
			log.Errorf("Shell connection failed %d times in a row, last error: %s. Run the command again.", failures, reason)
			cancel()
			return
		}
		r.waitToRetry(ctx, retryDelay(r.reconnectDelay, failures))
	}

	for {
		if ctx.Err() != nil || userCancelled.Load() || normalExit.Load() {
			log.Info("Shell exited, not reconnecting.")
			return
		}

		log.Info("Attempting to (re)connect")
		var requestId string

		wsConn, resp, err := r.dialUntilDone(ctx)
		if resp != nil {
			requestId = resp.Header.Get("X-Qovery-Request-Id")
			log.Info("Connected to shell with requestId: ", requestId)
		}
		if err != nil {
			if ctx.Err() != nil || userCancelled.Load() || normalExit.Load() {
				log.Info("User cancelled or shell exited during connection attempt.")
				continue
			}
			log.Errorf("WebSocket connection failed: %v %s", err, requestId)
			retryAfterFailure(err.Error())
			continue
		}
		session := &openSession{input: stdIn, ended: make(chan struct{})}
		if r.interactive {
			session.input = make(chan []byte)
		}
		open.Store(session)
		done := make(chan struct{})
		end := &sessionEnd{}
		go readWebsocketConnection(ctx, cancel, wsConn, requestId, r.out, done, &normalExit, end)

		pingTicker := time.NewTicker(PingInterval)
		var writeErr error

	wsLoop:
		for {
			select {
			case <-ctx.Done():
				break wsLoop
			case <-done:
				break wsLoop
			case msg := <-session.input:
				if writeErr = wsConn.WriteMessage(websocket.BinaryMessage, msg); writeErr != nil {
					log.Error("Write error:", writeErr)
					break wsLoop
				}
			case <-pingTicker.C:
				if writeErr = wsConn.WriteMessage(websocket.PingMessage, nil); writeErr != nil {
					log.Error("Ping error:", writeErr)
					break wsLoop
				}
			}

			if normalExit.Load() || userCancelled.Load() || ctx.Err() != nil {
				break wsLoop
			}
		}

		pingTicker.Stop()
		open.Store(nil)
		close(session.ended)
		_ = wsConn.Close()
		<-done

		// Cancel the context to notify readUserConsole
		if normalExit.Load() || userCancelled.Load() {
			cancel()
		}

		// Do NOT close stdIn — readUserConsole owns it and it is used across reconnects.
		if ctx.Err() != nil || normalExit.Load() || userCancelled.Load() {
			continue
		}
		// A session that showed output was a shell: whatever ends it later starts a new series of attempts
		if end.output {
			failures = 0
			r.waitToRetry(ctx, retryDelay(r.reconnectDelay, 1))
			continue
		}
		reason := end.reason
		if writeErr != nil {
			reason = writeErr.Error()
		}
		retryAfterFailure(reason)
	}
}

// sessionEnd is how a connection ended: whether the remote shell sent anything, and the error that closed it. It is
// written by readWebsocketConnection before it returns.
type sessionEnd struct {
	output bool
	reason string
}

// dialUntilDone returns once ctx ends even if the dial goes on: the access token lookup can't be cancelled.
func (r *shellRelay) dialUntilDone(ctx context.Context) (*websocket.Conn, *http.Response, error) {
	type result struct {
		conn *websocket.Conn
		resp *http.Response
		err  error
	}
	dialed := make(chan result, 1)
	go func() {
		conn, resp, err := r.dial(ctx)
		dialed <- result{conn, resp, err}
	}()
	select {
	case d := <-dialed:
		return d.conn, d.resp, d.err
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
}

func (r *shellRelay) waitToRetry(ctx context.Context, delay time.Duration) {
	log.Infof("Retrying in %g seconds, press Ctrl+C to stop.", delay.Seconds())
	if r.sleep != nil {
		r.sleep(ctx, delay)
		return
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// retryDelay is the wait after the given number of failed attempts in a row (from 1): first, doubled at each
// failure, at most MaxReconnectDelay/ReconnectDelay times first. It saturates instead of overflowing.
func retryDelay(first time.Duration, failures int) time.Duration {
	const factor = MaxReconnectDelay / ReconnectDelay
	ceiling := time.Duration(math.MaxInt64)
	if first <= ceiling/factor {
		ceiling = first * factor
	}
	delay := first
	for i := 1; i < failures && delay < ceiling; i++ {
		if delay > ceiling/2 {
			delay = ceiling
		} else {
			delay *= 2
		}
	}
	return delay
}

// firstReconnectDelay is ReconnectDelay, or the Go duration set in ReconnectDelayEnv when it is positive and at most
// MaxReconnectDelay.
func firstReconnectDelay() time.Duration {
	if delay, err := time.ParseDuration(os.Getenv(ReconnectDelayEnv)); err == nil && delay > 0 && delay <= MaxReconnectDelay {
		return delay
	}
	return ReconnectDelay
}

// relayTarget is the gateway endpoint of one run of the relay. Every dial of the run carries its sessionID as
// external_request_id, so that the gateway's logs tie the attempts of a run together.
type relayTarget struct {
	req       interface{}
	path      string
	sessionID string
}

func newRelayTarget(req interface{}, path string) relayTarget {
	return relayTarget{req: req, path: path, sessionID: uuid.NewString()}
}

func (t relayTarget) url() (string, error) {
	command, err := query.Values(t.req)
	if err != nil {
		return "", err
	}
	command.Set("external_request_id", t.sessionID)

	wsURL, err := url.Parse(fmt.Sprintf("%s%s", utils.WebsocketUrl(), t.path))
	if err != nil {
		return "", err
	}
	pattern := regexp.MustCompile("%5B([0-9]+)%5D=")
	wsURL.RawQuery = pattern.ReplaceAllString(command.Encode(), "[${1}]=")
	return wsURL.String(), nil
}

func (t relayTarget) dial(ctx context.Context) (*websocket.Conn, *http.Response, error) {
	wsURL, err := t.url()
	if err != nil {
		return nil, nil, err
	}

	tokenType, token, err := utils.GetAccessToken(false)
	if err != nil {
		return nil, nil, err
	}

	headers := http.Header{"Authorization": {utils.GetAuthorizationHeaderValue(tokenType, token)}}
	conn, resp, err := websocket.DefaultDialer.DialContext(ctx, wsURL, headers)
	return conn, resp, err
}

func readWebsocketConnection(ctx context.Context, cancel context.CancelFunc, wsConn *websocket.Conn, requestId string, out io.Writer, done chan struct{}, normalExit *atomic.Bool, end *sessionEnd) {
	var once sync.Once
	safeClose := func() {
		once.Do(func() {
			select {
			case <-done:
				// already closed
			default:
				close(done)
			}
		})
	}
	defer safeClose()

	// Set an initial read deadline. The pong handler refreshes it on every
	// pong so that idle-but-healthy sessions are not torn down; only truly
	// dead connections (no pong for ReadTimeout) are detected and closed.
	_ = wsConn.SetReadDeadline(time.Now().Add(ReadTimeout))
	// SetReadDeadline failure in the pong handler would surface as a ReadMessage error on
	// the next iteration, but cannot happen on a healthy net.Conn.
	wsConn.SetPongHandler(func(string) error {
		return wsConn.SetReadDeadline(time.Now().Add(ReadTimeout))
	})

	for {
		select {
		case <-ctx.Done():
			return
		default:
			msgType, msg, err := wsConn.ReadMessage()
			if err != nil {
				end.reason = err.Error()
				var e *websocket.CloseError
				if !errors.As(err, &e) {
					log.Errorf("error while reading on websocket %s: %v  ", requestId, err)
					return
				}
				switch {
				case e.Code == websocket.CloseNormalClosure:
					log.Info("** shell terminated bye **")
					normalExit.Store(true)
				case e.Code == 1007 || e.Code == 1008: // same as IsPermanentCloseError
					log.Errorf("Shell connection %s rejected: check your permissions or run 'qovery auth'", requestId)
					cancel()
				case IsAgentResponseTimeout(err): // must come before generic 1011 branch
					log.Warnf("Shell session %s timed out while the agent was preparing your connection. Retrying...", requestId)
				case e.Code == 1011:
					log.Warnf("%s Closing %s and Retrying...", ServiceUnavailableMessage("Shell"), requestId)
				default:
					log.Errorf("connection %s closed by server: %v", requestId, e)
				}
				return
			}

			if msgType == websocket.CloseMessage {
				normalExit.Store(true)
				return
			}

			if msgType != websocket.BinaryMessage {
				continue
			}
			end.output = true

			if _, err = out.Write(msg); err != nil {
				log.Errorf("error while writing in console: %v", err)
				return
			}
		}
	}
}

// HasStopKey tells whether keys read from a raw terminal hold a Ctrl+C or a Ctrl+D.
func HasStopKey(keys []byte) bool {
	return bytes.ContainsAny(keys, "\x03\x04")
}

func readUserConsole(ctx context.Context, cancel context.CancelFunc, stop func(), in io.Reader, interactive bool, stdIn chan []byte, open *atomic.Pointer[openSession], normalExit *atomic.Bool) {
	buffer := make([]byte, StdinBufferSize)
	// Persistent buffer to handle fragmented bracketed paste sequences
	var pendingBytes []byte
	var session *openSession
	// Piped stdin keeps these: what was read waits for whichever session opens next.
	input, ended := stdIn, chan struct{}(nil)

	for {
		if ctx.Err() != nil || normalExit.Load() {
			return
		}

		count, err := in.Read(buffer)
		if err != nil {
			// In non-interactive mode (piped stdin), EOF means the input stream
			// is exhausted but the remote command may still produce output. We
			// flush any buffered bytes, then send EOT (0x04) so the remote PTY
			// line discipline propagates EOF to the remote process. Without
			// this, commands like `cat < file` or `sh -s < script.sh` hang
			// forever. The websocket loop stays open so we can drain remote
			// stdout until the server closes the session.
			if !interactive && errors.Is(err, io.EOF) {
				if len(pendingBytes) > 0 {
					select {
					case <-ctx.Done():
						return
					case stdIn <- pendingBytes:
					}
				}
				select {
				case <-ctx.Done():
				case stdIn <- []byte{0x04}:
				}
				return
			}
			log.Error("error while reading on console:", err)
			cancel()
			return
		}

		// In an open session Ctrl+C goes to the remote process, to kill commands inside the container
		if interactive {
			current := open.Load()
			if current == nil {
				if HasStopKey(buffer[:count]) {
					stop()
					return
				}
				continue
			}
			if current != session {
				session, input, ended, pendingBytes = current, current.input, current.ended, nil
			}
		}

		// Combine pending bytes from previous read with new data
		data := append(pendingBytes, buffer[0:count]...)

		// Handle fragmentation of bracketed paste sequences
		// Instead of filtering them out, we ensure they are sent complete
		toSend, pending := handleBracketedPasteFragmentation(data)
		pendingBytes = pending

		if len(toSend) > 0 {
			select {
			case <-ctx.Done():
				return
			case <-ended:
			case input <- toSend:
			}
		}
	}
}

// handleBracketedPasteFragmentation ensures bracketed paste sequences are sent complete
// to prevent Terminal.app's fragmentation issues from corrupting the stream.
// If a potential sequence is incomplete at the end, it's buffered for the next read.
// Returns: (data to send, pending bytes that might be part of an incomplete sequence)
func handleBracketedPasteFragmentation(data []byte) ([]byte, []byte) {
	// Look for ESC at the end that could be the start of a bracketed paste sequence
	// The sequences are: ESC[200~ (start) and ESC[201~ (end)
	// We need to check if we have a potentially incomplete sequence at the end

	if len(data) == 0 {
		return data, nil
	}

	// Check if the end of data could be the start of a bracketed paste sequence
	// ESC[200~ or ESC[201~ are 6 bytes long
	for checkLen := 1; checkLen < 6 && checkLen <= len(data); checkLen++ {
		tail := data[len(data)-checkLen:]

		// Check if this could be the start of ESC[200~ or ESC[201~
		if isPotentialBracketedPastePrefix(tail) {
			// Buffer these bytes for the next read
			return data[:len(data)-checkLen], tail
		}
	}

	// No incomplete sequence detected, send everything
	return data, nil
}

// isPotentialBracketedPastePrefix checks if data could be the start of a bracketed paste sequence
func isPotentialBracketedPastePrefix(data []byte) bool {
	bracketedPasteStart := []byte{0x1b, '[', '2', '0', '0', '~'}
	bracketedPasteEnd := []byte{0x1b, '[', '2', '0', '1', '~'}

	if len(data) == 0 || len(data) >= 6 {
		return false
	}

	// Check if it matches the start of either sequence
	matchesStart := true
	matchesEnd := true

	for i := 0; i < len(data); i++ {
		if data[i] != bracketedPasteStart[i] {
			matchesStart = false
		}
		if data[i] != bracketedPasteEnd[i] {
			matchesEnd = false
		}
	}

	return matchesStart || matchesEnd
}
