package podaccess

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/containerd/console"
	"github.com/qovery/qovery-client-go"
	"golang.org/x/term"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/scheme"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/client-go/transport/spdy"
	utilexec "k8s.io/client-go/util/exec"

	"github.com/qovery/qovery-cli/pkg"
)

const (
	reasonEphemeral   = "ephemeral"
	maxDirectFailures = 3
	// A connection that lasted this long resets the backoff and the failure count.
	stableConnection = 30 * time.Second
)

var backoffSteps = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second}

// backoff is the wait before reconnect number attempt, with jitter in [0, 1) adding up to 20 %.
func backoff(attempt int, jitter float64) time.Duration {
	step := backoffSteps[min(attempt, len(backoffSteps)-1)]
	return step + time.Duration(float64(step)*0.2*jitter)
}

type streams struct {
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
	tty    bool
	size   *remotecommand.TerminalSize
	// upgraded is called once the API server accepted the exec.
	upgraded func()
}

// attempt is how one shell connection ended. A command run without a terminal (tty false) that was upgraded has run
// in the pod: it is never run again.
type attempt struct {
	upgraded bool
	tty      bool
	stable   bool
	expired  bool
	// stopped is a stop key typed before the connection opened.
	stopped bool
	err     error
}

type shellSession struct {
	*direct
	req          issueRequest
	command      []string
	streams      func(ctx context.Context) (streams, error)
	relayInput   func() io.Reader
	inputDropper func() func(ctx context.Context) bool
	closeConsole func()
	exec         func(ctx context.Context, cred *credential, command []string, st streams) error
	jitter       func() float64
}

// ExecShellDirect opens the shell through the cluster's Kubernetes API, and runs relay when it can't. relay reads the
// user's input from stdin when it is not nil: what the direct path read from the terminal and didn't send. The CLI
// exits with the remote command's exit code, or 1 on a refusal or a command that failed; after relay, as relay does.
func ExecShellDirect(req *pkg.ShellRequest, relay func(stdin io.Reader)) {
	notice := &notifier{w: os.Stderr}
	if req.EphemeralMode != "" {
		notice.fallback(&fallbackError{reason: reasonEphemeral})
		relay(nil)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	go func() {
		select {
		case <-signals:
			cancel()
		case <-ctx.Done():
		}
	}()

	console := &terminal{notice: notice, stdin: os.Stdin, isTerminal: term.IsTerminal(int(os.Stdin.Fd()))}
	session := &shellSession{
		direct:       newDirect(string(req.ClusterID), notice),
		req:          issueRequest{ServiceID: string(req.ServiceID), Action: qovery.PODACCESSCREDENTIALACTION_SHELL, PodName: req.PodName, ContainerName: req.ContainerName},
		command:      req.Command,
		streams:      console.streams,
		relayInput:   console.relayInput,
		inputDropper: console.inputDropper,
		closeConsole: console.close,
		exec:         execInPod,
		jitter:       rand.Float64,
	}
	if code := session.runOrRelay(ctx, relay); code != 0 {
		os.Exit(code)
	}
}

// runOrRelay returns the exit code of the direct session, or 0 once relay ran.
func (s *shellSession) runOrRelay(ctx context.Context, relay func(stdin io.Reader)) int {
	fallback, code := s.run(ctx)
	s.closeConsole()
	if fallback != nil {
		s.notice.fallback(fallback)
		relay(s.relayInput())
	}
	return code
}

// run returns the reason to use the relay, or nil and the exit code once the shell is over.
func (s *shellSession) run(ctx context.Context) (*fallbackError, int) {
	failures, waits := 0, 0
	for {
		a := s.connectOnce(ctx)
		var exitErr utilexec.ExitError
		switch {
		case ctx.Err() != nil:
			return nil, 0
		case a.stopped:
			s.notice.say("Shell exited, not reconnecting.")
			return nil, 0
		case a.expired && a.upgraded && !a.tty:
			s.notice.say("Direct access credential expired: the command was stopped and is not run again.")
			return nil, 1
		case a.expired:
			s.notice.say("Direct access credential expired: reconnecting with a new one.")
			failures, waits = 0, 0
			continue
		case a.err == nil:
			return nil, 0
		case errors.As(a.err, &exitErr):
			return nil, exitErr.ExitStatus()
		case errors.Is(a.err, errRefused):
			s.notice.say("Shell connection rejected: check your permissions or run 'qovery auth'")
			return nil, 1
		case a.upgraded && commandFailed(a.err):
			s.notice.say("Direct shell failed: %s", printable(shorten(a.err.Error())))
			return nil, 1
		case a.upgraded && !a.tty:
			s.notice.say("Direct shell connection lost: the command is not run again.")
			s.notice.say("%s", printable(shorten(a.err.Error())))
			return nil, 1
		case a.stable:
			failures, waits = 0, 0
			s.notice.say("Direct shell connection lost: reconnecting.")
		default:
			fallback := asFallback(a.err)
			failures++
			if !fallback.retry || failures >= maxDirectFailures {
				return fallback, 0
			}
			s.notice.failed(fallback, "retrying")
		}
		if !s.waitToReconnect(ctx, backoff(waits, s.jitter())) {
			s.notice.say("Shell exited, not reconnecting.")
			return nil, 0
		}
		waits++
	}
}

// waitToReconnect returns false when the user stopped the shell during the wait.
func (s *shellSession) waitToReconnect(ctx context.Context, wait time.Duration) bool {
	ctx, endWait := context.WithCancel(ctx)
	defer endWait()
	keys := &keyWatch{dropper: s.inputDropper, cancel: endWait}
	keys.start(ctx)
	waited := s.clock.sleep(ctx, wait)
	keys.stop()
	return !keys.stopped.Load() && waited
}

// connectOnce runs one shell connection with a new credential, and stops it on a stop key typed before it opened.
func (s *shellSession) connectOnce(ctx context.Context) attempt {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	keys := &keyWatch{dropper: s.inputDropper, cancel: cancel}
	keys.start(ctx)
	a := s.connect(ctx, keys)
	keys.stop()
	a.stopped = keys.stopped.Load()
	return a
}

// connect runs one shell connection. stable means it lasted stableConnection.
func (s *shellSession) connect(ctx context.Context, keys *keyWatch) attempt {
	cred, err := s.issueReachable(ctx, s.req)
	if err != nil {
		return attempt{err: err}
	}
	var started time.Time
	var upgraded atomic.Bool
	tty := false
	expired, err := s.untilExpiry(ctx, cred, "this shell", func(ctx context.Context) error {
		return s.retryPinDenial(ctx, cred, func() error {
			st, err := s.streams(ctx)
			if err != nil {
				return err
			}
			// The first connection puts the terminal in raw mode: from then on Ctrl+C is a key, not a signal.
			keys.start(ctx)
			st.upgraded = func() {
				keys.stop()
				upgraded.Store(true)
			}
			tty, started = st.tty, s.clock.now()
			return s.exec(ctx, cred, s.command, st)
		})
	})
	stable := !started.IsZero() && s.clock.now().Sub(started) >= stableConnection
	return attempt{upgraded: upgraded.Load(), tty: tty, stable: stable, expired: expired, err: err}
}

// keyWatch drops what the user types while no connection is open, and cancels on a stop key.
type keyWatch struct {
	dropper func() func(ctx context.Context) bool
	cancel  context.CancelFunc
	stopped atomic.Bool
	mu      sync.Mutex
	end     context.CancelFunc
	done    chan struct{}
}

// start does nothing once a watch started, or while the keys can't be watched yet.
func (w *keyWatch) start(ctx context.Context) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done != nil {
		return
	}
	drop := w.dropper()
	if drop == nil {
		return
	}
	ctx, end := context.WithCancel(ctx)
	done := make(chan struct{})
	w.end, w.done = end, done
	go func() {
		defer close(done)
		if drop(ctx) {
			w.stopped.Store(true)
			w.cancel()
		}
	}()
}

// stop ends the watch and waits for it, so that the connection reads every key typed after.
func (w *keyWatch) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done != nil {
		w.end()
		<-w.done
	}
}

func execInPod(ctx context.Context, cred *credential, command []string, st streams) error {
	cfg := restConfig(cred)
	cfg.WrapTransport = func(rt http.RoundTripper) http.RoundTripper { return upgradeWatcher{rt: rt, upgraded: st.upgraded} }
	core, err := corev1client.NewForConfig(cfg)
	if err != nil {
		return err
	}
	execURL := core.RESTClient().Post().Namespace(cred.Namespace).Resource("pods").Name(cred.PodName).SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: cred.ContainerName, Command: command, Stdin: true, Stdout: true, Stderr: !st.tty, TTY: st.tty,
		}, scheme.ParameterCodec).URL()
	transport, upgrader, err := spdy.RoundTripperFor(cfg)
	if err != nil {
		return err
	}
	// A redirect would carry the bearer token to wherever the API server points.
	spdyExecutor, err := remotecommand.NewSPDYExecutorRejectRedirects(transport, upgrader, http.MethodPost, execURL)
	if err != nil {
		return err
	}
	wsExecutor, err := remotecommand.NewWebSocketExecutor(cfg, http.MethodGet, execURL.String())
	if err != nil {
		return err
	}
	executor, err := remotecommand.NewFallbackExecutor(wsExecutor, spdyExecutor, shouldUseSPDY)
	if err != nil {
		return err
	}
	opts := remotecommand.StreamOptions{Stdin: st.stdin, Stdout: st.stdout, Stderr: st.stderr, Tty: st.tty}
	if st.size != nil {
		opts.TerminalSizeQueue = &onceSize{size: st.size}
	}
	return executor.StreamWithContext(ctx, opts)
}

// terminal opens the console on the first connection. One goroutine reads stdin for the whole run and hands what it
// read to each connection in turn, then to the relay. Only the keys typed in a terminal between two connections are lost.
type terminal struct {
	notice     *notifier
	stdin      io.Reader
	isTerminal bool
	console    console.Console
	size       *remotecommand.TerminalSize
	input      *sharedInput
}

func (t *terminal) streams(ctx context.Context) (streams, error) {
	if t.input == nil {
		in := t.stdin
		if t.isTerminal {
			current := console.Current()
			if err := current.SetRaw(); err != nil {
				return streams{}, err
			}
			t.console, in = current, current
			t.notice.raw.Store(true)
			if size, err := current.Size(); err == nil {
				t.size = &remotecommand.TerminalSize{Width: size.Width, Height: size.Height}
			}
		}
		data := make(chan []byte)
		t.input = &sharedInput{data: data}
		go readInput(in, data)
	}
	st := streams{stdin: inputReader{ctx: ctx, input: t.input}, stdout: os.Stdout, tty: t.console != nil, size: t.size}
	if t.console != nil {
		st.stdout = t.console
	} else {
		st.stderr = os.Stderr
	}
	return st, nil
}

// relayInput is the input the relay reads instead of stdin, or nil when the direct path never read stdin.
func (t *terminal) relayInput() io.Reader {
	if t.input == nil {
		return nil
	}
	return inputReader{ctx: context.Background(), input: t.input}
}

// inputDropper returns what drops the user's keys, or nil when stdin is piped or a terminal not in raw mode yet:
// Ctrl+C is then a signal. Its caller's goroutine must be the one that runs streams.
func (t *terminal) inputDropper() func(ctx context.Context) bool {
	if !t.isTerminal || t.input == nil {
		return nil
	}
	return t.input.drop
}

func (t *terminal) close() {
	if t.console != nil {
		_ = t.console.Reset()
		t.notice.raw.Store(false)
	}
}

func readInput(in io.Reader, data chan<- []byte) {
	defer close(data)
	buf := make([]byte, pkg.StdinBufferSize)
	for {
		n, err := in.Read(buf)
		if n > 0 {
			data <- bytes.Clone(buf[:n])
		}
		if err != nil {
			return
		}
	}
}

// sharedInput is stdin as readInput read it, with what a reader took from it and didn't consume.
type sharedInput struct {
	mu      sync.Mutex
	data    <-chan []byte
	pending []byte
}

func (in *sharedInput) drop(ctx context.Context) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.pending = nil
	for {
		select {
		case <-ctx.Done():
			return false
		case keys, ok := <-in.data:
			if !ok {
				return false
			}
			if pkg.HasStopKey(keys) {
				return true
			}
		}
	}
}

// inputReader reads the shared input for one connection, and gives EOF once that connection is over.
type inputReader struct {
	ctx   context.Context
	input *sharedInput
}

func (r inputReader) Read(p []byte) (int, error) {
	in := r.input
	in.mu.Lock()
	defer in.mu.Unlock()
	if len(in.pending) == 0 {
		select {
		case <-r.ctx.Done():
			return 0, io.EOF
		case data, ok := <-in.data:
			if !ok {
				return 0, io.EOF
			}
			in.pending = data
			if r.ctx.Err() != nil {
				return 0, io.EOF
			}
		}
	}
	n := copy(p, in.pending)
	in.pending = in.pending[n:]
	return n, nil
}

// onceSize sends the initial terminal size, as the relay does: no resize.
type onceSize struct{ size *remotecommand.TerminalSize }

func (o *onceSize) Next() *remotecommand.TerminalSize {
	size := o.size
	o.size = nil
	return size
}
