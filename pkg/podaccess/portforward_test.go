package podaccess

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	streamhttp "k8s.io/streaming/pkg/httpstream"
	streamspdy "k8s.io/streaming/pkg/httpstream/spdy"
)

// fakeStream is one stream of a fake API server connection; pod is the API server's side of a data stream.
type fakeStream struct {
	net.Conn
	headers http.Header
	// readOnly is the error stream: like SPDY, Close only ends the client's half, which never writes.
	readOnly bool
}

func (s *fakeStream) Close() error {
	if s.readOnly {
		return nil
	}
	return s.Conn.Close()
}

func (s *fakeStream) Reset() error         { return s.Conn.Close() }
func (s *fakeStream) Headers() http.Header { return s.headers }
func (s *fakeStream) Identifier() uint32   { return 0 }

type fakeStreamConn struct {
	mu      sync.Mutex
	token   string
	headers []http.Header
	pod     chan net.Conn
	closed  chan struct{}
	// errorMessage is what the API server sends on the error stream.
	errorMessage string
}

func newFakeStreamConn(token string) *fakeStreamConn {
	return &fakeStreamConn{token: token, pod: make(chan net.Conn, 1), closed: make(chan struct{})}
}

func (c *fakeStreamConn) CreateStream(headers http.Header) (streamhttp.Stream, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.headers = append(c.headers, headers.Clone())
	local, remote := net.Pipe()
	errorStream := headers.Get("streamType") == "error"
	if errorStream {
		go func() {
			_, _ = remote.Write([]byte(c.errorMessage))
			_ = remote.Close()
		}()
	} else {
		c.pod <- remote
	}
	return &fakeStream{Conn: local, headers: headers, readOnly: errorStream}, nil
}

func (c *fakeStreamConn) Close() error {
	select {
	case <-c.closed:
	default:
		close(c.closed)
	}
	return nil
}
func (c *fakeStreamConn) CloseChan() <-chan bool             { return nil }
func (c *fakeStreamConn) SetIdleTimeout(time.Duration)       {}
func (c *fakeStreamConn) RemoveStreams(...streamhttp.Stream) {}

// syncBuffer is the output of connections handled side by side.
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

type forwardHarness struct {
	errorMessage string
	// lifetime is how long each issued credential is valid; zero means one hour.
	lifetime time.Duration
	clock    *fakeClock
	out      syncBuffer
	mu       sync.Mutex
	issues   int
	conns    []*fakeStreamConn
	relayed  []net.Conn
	f        *forwarder
}

func newForwardHarness(t *testing.T, issue func(n int) error) *forwardHarness {
	t.Helper()
	h := &forwardHarness{clock: &fakeClock{now: serverDate}}
	now := serverDate
	d := &direct{
		probe:  func(context.Context, *credential) error { return nil },
		cache:  testReachability(t, &now),
		clock:  h.clock.clock(),
		notice: &notifier{w: &h.out},
	}
	d.issue = func(_ context.Context, req issueRequest) (*credential, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.issues++
		assert.Zero(t, req.DurationSeconds, "q-core's default of one hour, as for the shell")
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
	h.f = &forwarder{
		direct: d,
		req:    issueRequest{ServiceID: "service-1"},
		port:   8080,
		dial: func(cred *credential) (streamhttp.Connection, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			conn := newFakeStreamConn(cred.token)
			conn.errorMessage = h.errorMessage
			h.conns = append(h.conns, conn)
			return conn, nil
		},
		relay: func(conn net.Conn) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.relayed = append(h.relayed, conn)
			_ = conn.Close()
		},
	}
	return h
}

// connect hands the forwarder a local connection and returns the client's side of it.
func (h *forwardHarness) connect() (client net.Conn, done chan struct{}) {
	client, local := net.Pipe()
	done = make(chan struct{})
	go func() {
		h.f.handle(context.Background(), local)
		close(done)
	}()
	return client, done
}

func noForwardIssueError(int) error { return nil }

func TestDirectForwardStreamHeaders(t *testing.T) {
	h := newForwardHarness(t, noForwardIssueError)

	client, done := h.connect()
	_, err := client.Write([]byte("ping"))
	require.NoError(t, err)
	pod := <-waitForConn(t, h).pod
	buf := make([]byte, 4)
	_, err = io.ReadFull(pod, buf)
	require.NoError(t, err)
	_, err = pod.Write([]byte("pong"))
	require.NoError(t, err)
	_, err = io.ReadFull(client, buf)
	require.NoError(t, err)
	_ = pod.Close()
	<-done

	assert.Equal(t, "pong", string(buf))
	require.Len(t, h.conns[0].headers, 2)
	assert.Equal(t, http.Header{"Streamtype": {"error"}, "Port": {"8080"}, "Requestid": {"0"}}, h.conns[0].headers[0])
	assert.Equal(t, http.Header{"Streamtype": {"data"}, "Port": {"8080"}, "Requestid": {"0"}}, h.conns[0].headers[1])
}

func TestDirectForwardSharesOneCredential(t *testing.T) {
	h := newForwardHarness(t, noForwardIssueError)

	for range 2 {
		client, done := h.connect()
		_ = client.Close()
		<-done
	}

	assert.Equal(t, 1, h.issues)
	require.Len(t, h.conns, 2)
	assert.Equal(t, "token-1", h.conns[0].token)
	assert.Equal(t, "token-1", h.conns[1].token)
	assert.Empty(t, h.relayed)
}

func TestDirectForwardRenewsNearExpiry(t *testing.T) {
	h := newForwardHarness(t, noForwardIssueError)
	connect := func() {
		client, done := h.connect()
		_ = client.Close()
		<-done
	}

	connect()
	h.clock.advance(time.Hour - renewMargin - time.Second)
	connect()
	h.clock.advance(time.Second)
	connect()

	assert.Equal(t, 2, h.issues)
	require.Len(t, h.conns, 3)
	assert.Equal(t, []string{"token-1", "token-1", "token-2"}, []string{h.conns[0].token, h.conns[1].token, h.conns[2].token})
}

func TestDirectForwardRenewsARefusedCredential(t *testing.T) {
	h := newForwardHarness(t, noForwardIssueError)
	dial := h.f.dial
	h.f.dial = func(cred *credential) (streamhttp.Connection, error) {
		if cred.token == "token-1" {
			return nil, forbidden()
		}
		return dial(cred)
	}

	for range 2 {
		client, done := h.connect()
		_ = client.Close()
		<-done
	}

	assert.Equal(t, 2, h.issues)
	assert.Len(t, h.relayed, 1)
	require.Len(t, h.conns, 1)
	assert.Equal(t, "token-2", h.conns[0].token)
}

func TestDirectForwardConnectionsShareOneIssue(t *testing.T) {
	h := newForwardHarness(t, noForwardIssueError)
	release := make(chan struct{})
	var issues atomic.Int32
	h.f.issue = func(context.Context, issueRequest) (*credential, error) {
		issues.Add(1)
		<-release
		return nil, &fallbackError{reason: "agent_error", retry: true}
	}
	var done []chan struct{}
	for range 5 {
		client, finished := h.connect()
		defer func() { _ = client.Close() }()
		done = append(done, finished)
	}
	time.Sleep(100 * time.Millisecond)
	close(release)
	for _, finished := range done {
		<-finished
	}

	assert.Equal(t, int32(1), issues.Load(), "one issue, its error shared by every connection asking meanwhile")
	assert.Len(t, h.relayed, 5)
	assert.Equal(t, int32(1), h.f.failures.Load(), "a shared failure counts once")
	assert.False(t, h.f.relayAll.Load())
	assert.Equal(t, 1, strings.Count(h.out.String(), "Direct access failed (agent_error)"), "and is reported once")
}

func TestDirectForwardFallsBackPerConnection(t *testing.T) {
	h := newForwardHarness(t, func(n int) error {
		if n == 1 {
			return &fallbackError{reason: "agent_timeout", retry: true}
		}
		return nil
	})

	for range 2 {
		client, done := h.connect()
		_ = client.Close()
		<-done
	}

	assert.Len(t, h.relayed, 1)
	assert.Len(t, h.conns, 1)
	assert.False(t, h.f.relayAll.Load())
	assert.Contains(t, h.out.String(), "Direct access failed (agent_timeout): using the Qovery relay for this connection.\n")
}

func TestDirectForwardRelayAfterThreeFailures(t *testing.T) {
	h := newForwardHarness(t, func(int) error { return &fallbackError{reason: "agent_error", retry: true} })

	for range 4 {
		client, done := h.connect()
		_ = client.Close()
		<-done
	}

	assert.Equal(t, 3, h.issues)
	assert.Len(t, h.relayed, 4)
	assert.True(t, h.f.relayAll.Load())
	assert.Equal(t, "Direct access failed (agent_error): using the Qovery relay for this connection.\n"+
		"Direct access failed (agent_error): using the Qovery relay for this connection.\n"+
		"Direct access unavailable (agent_error): using the Qovery relay.\n", h.out.String())
}

func TestDirectForwardExpiredCredentialsCountAsFailures(t *testing.T) {
	h := newForwardHarness(t, noForwardIssueError)
	h.lifetime = -time.Second

	for range 4 {
		client, done := h.connect()
		_ = client.Close()
		<-done
	}

	assert.Equal(t, 3, h.issues)
	assert.Len(t, h.relayed, 4)
	for _, conn := range h.conns {
		assert.Empty(t, conn.headers, "an expired credential opens no stream")
		select {
		case <-conn.closed:
		default:
			t.Error("the dialed connection is closed")
		}
	}
	assert.Contains(t, h.out.String(), "Direct access failed (credential_expired): using the Qovery relay for this connection.\n")
	assert.Contains(t, h.out.String(), "Direct access unavailable (credential_expired): using the Qovery relay.\n")
}

func TestDirectForwardRateLimitedUsesRelayPerConnection(t *testing.T) {
	h := newForwardHarness(t, func(int) error { return &fallbackError{reason: reasonRateLimited} })

	for range 4 {
		client, done := h.connect()
		_ = client.Close()
		<-done
	}

	assert.Equal(t, 4, h.issues, "every connection tries direct again")
	assert.Len(t, h.relayed, 4)
	assert.False(t, h.f.relayAll.Load())
	assert.Equal(t, strings.Repeat("Direct access failed (rate_limited): using the Qovery relay for this connection.\n", 4), h.out.String())
}

func TestDirectForwardRateLimitWaitsRetryAfter(t *testing.T) {
	h := newForwardHarness(t, func(n int) error {
		if n == 1 {
			return &fallbackError{reason: reasonRateLimited, retryAfter: 30 * time.Second}
		}
		return nil
	})
	connect := func() {
		client, done := h.connect()
		_ = client.Close()
		<-done
	}

	connect()
	h.clock.advance(29 * time.Second)
	connect()
	h.clock.advance(time.Second)
	connect()

	assert.Equal(t, 2, h.issues, "no q-core call until Retry-After")
	assert.Len(t, h.relayed, 2)
	assert.Equal(t, "Direct access failed (rate_limited): using the Qovery relay for new connections for 30s.\n", h.out.String())
}

func TestDirectForwardRateLimitWaitIsBounded(t *testing.T) {
	h := newForwardHarness(t, func(n int) error {
		if n == 1 {
			return &fallbackError{reason: reasonRateLimited, retryAfter: time.Hour}
		}
		return nil
	})

	for _, wait := range []time.Duration{0, maxRateLimitWait} {
		h.clock.advance(wait)
		client, done := h.connect()
		_ = client.Close()
		<-done
	}

	assert.Equal(t, 2, h.issues)
	assert.Contains(t, h.out.String(), "for new connections for 1m0s.")
}

func TestDirectForwardRateLimitIsNotAFailure(t *testing.T) {
	reasons := []error{
		&fallbackError{reason: "agent_error", retry: true},
		&fallbackError{reason: "agent_error", retry: true},
		&fallbackError{reason: reasonRateLimited},
		&fallbackError{reason: "agent_error", retry: true},
	}
	h := newForwardHarness(t, func(n int) error { return reasons[n-1] })
	switched := []bool{}

	for range 4 {
		client, done := h.connect()
		_ = client.Close()
		<-done
		switched = append(switched, h.f.relayAll.Load())
	}

	assert.Equal(t, []bool{false, false, false, true}, switched, "the third failure is the fourth connection")
}

func TestDirectForwardLastingReasonUsesRelayForEveryConnection(t *testing.T) {
	h := newForwardHarness(t, func(int) error { return &fallbackError{reason: "setting_off"} })

	for range 2 {
		client, done := h.connect()
		_ = client.Close()
		<-done
	}

	assert.Equal(t, 1, h.issues)
	assert.Len(t, h.relayed, 2)
	assert.Equal(t, "Direct access unavailable (setting_off): using the Qovery relay.\n", h.out.String())
}

func TestDialPortForwardClosesAStalledSPDYUpgrade(t *testing.T) {
	closed := make(chan struct{})
	apiServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") == "websocket" {
			http.Error(w, "websocket not served", http.StatusBadRequest)
			return
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, conn)
		close(closed)
	}))
	defer apiServer.Close()
	cred := credentialFor(t, apiServer.URL, apiServer)
	cred.Namespace, cred.PodName = "z-env", "app-0"
	start := time.Now()

	_, err := dialPortForward(cred, 200*time.Millisecond)

	var fb *fallbackError
	require.ErrorAs(t, err, &fb)
	assert.Equal(t, reasonStreamFailed, fb.reason)
	assert.True(t, fb.retry)
	assert.Less(t, time.Since(start), 2*time.Second)
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("the stalled SPDY connection is never closed")
	}
}

func TestDirectForwardRetriesPinDenialThenRelays(t *testing.T) {
	h := newForwardHarness(t, noForwardIssueError)
	dials := 0
	h.f.dial = func(*credential) (streamhttp.Connection, error) {
		dials++
		return nil, forbidden()
	}

	client, done := h.connect()
	_ = client.Close()
	<-done

	assert.Equal(t, 13, dials, "denials from 0 s to 3 s, every 250 ms")
	assert.Len(t, h.relayed, 1)
	assert.Contains(t, h.out.String(), "Direct access failed (pin_denied)")
}

func TestDirectForwardClosesAtExpiry(t *testing.T) {
	h := newForwardHarness(t, noForwardIssueError)

	client, done := h.connect()
	pod := <-waitForConn(t, h).pod
	h.clock.mu.Lock()
	timers := h.clock.timers
	h.clock.mu.Unlock()
	require.Len(t, timers, 2)
	assert.Equal(t, 55*time.Minute, timers[0].after)
	assert.Equal(t, time.Hour, timers[1].after)
	timers[0].fire()
	timers[1].fire()
	<-done

	_, err := client.Read(make([]byte, 1))
	assert.Error(t, err, "the local connection is closed")
	_ = pod.Close()
	assert.Contains(t, h.out.String(), "Direct access credential expires in 5 minutes: the connection from pipe closes at 11:00:00.\n")
	assert.Contains(t, h.out.String(), "Direct access credential expired: the connection from pipe is closed.\n")
}

func waitForConn(t *testing.T, h *forwardHarness) *fakeStreamConn {
	t.Helper()
	require.Eventually(t, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.conns) == 1
	}, time.Second, time.Millisecond)
	return h.conns[0]
}

func TestDirectForwardRefusalClosesConnection(t *testing.T) {
	h := newForwardHarness(t, func(int) error { return errRefused })

	client, done := h.connect()
	_ = client.Close()
	<-done

	assert.Empty(t, h.relayed)
	assert.False(t, h.f.relayAll.Load())
	assert.Equal(t, "Port-forward connection rejected: check your permissions or run 'qovery auth'\n", h.out.String())
}

func TestDialPortForwardSendsCredentialAndKeepsForbiddenTyped(t *testing.T) {
	var requests []*http.Request
	apiServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"This credential is not pinned to this pod.","reason":"Forbidden","code":403}`))
	}))
	defer apiServer.Close()
	cred := credentialFor(t, apiServer.URL, apiServer)
	cred.Namespace, cred.PodName = "z-env", "app-0"

	_, err := dialPortForward(cred, time.Second)

	assert.True(t, isForbidden(err), "%v", err)
	require.Len(t, requests, 1, "no SPDY retry after a 403")
	assert.Equal(t, "/api/v1/namespaces/z-env/pods/app-0/portforward", requests[0].URL.Path)
	assert.Equal(t, "Bearer "+testToken, requests[0].Header.Get("Authorization"))
}

func TestDialPortForwardNeverFollowsARedirect(t *testing.T) {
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

	_, err := dialPortForward(cred, time.Second)

	assert.Error(t, err)
	assert.Equal(t, []string{"GET /api/v1/namespaces/z-env/pods/app-0/portforward", "POST /api/v1/namespaces/z-env/pods/app-0/portforward"}, paths)
}

func TestDialPortForwardBoundsAStalledUpgrade(t *testing.T) {
	release := make(chan struct{})
	apiServer := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer apiServer.Close()
	defer close(release)
	cred := credentialFor(t, apiServer.URL, apiServer)
	cred.Namespace, cred.PodName = "z-env", "app-0"
	start := time.Now()

	_, err := dialPortForward(cred, 200*time.Millisecond)

	assert.Error(t, err)
	assert.Less(t, time.Since(start), 2*time.Second)
}

func TestDirectForwardRelaysOnlyBeforeAnyByteMoved(t *testing.T) {
	h := newForwardHarness(t, noForwardIssueError)
	h.errorMessage = "error forwarding port 8080 to pod app-0: connection refused"
	relayStarted, relayed := make(chan struct{}), make(chan string, 1)
	h.f.relay = func(conn net.Conn) {
		close(relayStarted)
		buf := make([]byte, len("GET / HTTP/1.1"))
		_, _ = io.ReadFull(conn, buf)
		relayed <- string(buf)
		_ = conn.Close()
	}

	client, done := h.connect()
	pod := <-waitForConn(t, h).pod
	_ = pod.Close()
	<-relayStarted
	_, err := client.Write([]byte("GET / HTTP/1.1"))
	require.NoError(t, err)
	<-done

	assert.Equal(t, "GET / HTTP/1.1", <-relayed, "the relay reads the connection from its first byte")
	assert.Contains(t, h.out.String(), "Direct access failed (stream_failed): using the Qovery relay for this connection.\n")
}

func TestDirectForwardRelaysWhenTheTunnelDropsBeforeAnyByte(t *testing.T) {
	h := newForwardHarness(t, noForwardIssueError)
	relayStarted := make(chan struct{})
	h.f.relay = func(conn net.Conn) {
		close(relayStarted)
		_ = conn.Close()
	}

	client, done := h.connect()
	pod := <-waitForConn(t, h).pod
	_ = pod.Close()
	<-done

	select {
	case <-relayStarted:
	default:
		t.Fatal("the connection is not handed to the relay")
	}
	_ = client.Close()
	assert.Equal(t, "Direct access failed (stream_failed): using the Qovery relay for this connection.\n"+
		"the port-forward stream closed before any byte moved\n", h.out.String())
}

func TestDirectForwardClientCloseIsNotADrop(t *testing.T) {
	h := newForwardHarness(t, noForwardIssueError)

	client, done := h.connect()
	_ = client.Close()
	<-done

	assert.Empty(t, h.relayed)
	assert.Empty(t, h.out.String())
}

func TestDirectForwardNeverRelaysBytesThePodGot(t *testing.T) {
	h := newForwardHarness(t, noForwardIssueError)
	h.errorMessage = "error forwarding port 8080 to pod app-0: connection reset"

	client, done := h.connect()
	go func() { _, _ = client.Write([]byte("POST /orders")) }()
	pod := <-waitForConn(t, h).pod
	_, _ = io.ReadFull(pod, make([]byte, len("POST /orders")))
	_ = pod.Close()
	<-done

	assert.Empty(t, h.relayed)
	_, err := client.Read(make([]byte, 1))
	assert.Error(t, err, "the local connection is closed, so the client retries on a new one")
	assert.Equal(t, "Port-forward connection terminated: error forwarding port 8080 to pod app-0: connection reset\n", h.out.String())
}

func TestDirectForwardClosesOnceThePodAnswered(t *testing.T) {
	h := newForwardHarness(t, noForwardIssueError)
	h.errorMessage = "lost connection to pod"

	client, done := h.connect()
	pod := <-waitForConn(t, h).pod
	go func() {
		_, _ = pod.Write([]byte("pong"))
		_ = pod.Close()
	}()
	_, _ = io.ReadFull(client, make([]byte, 4))
	<-done

	assert.Empty(t, h.relayed)
	assert.Equal(t, "Port-forward connection terminated: lost connection to pod\n", h.out.String())
}

// spdyEchoServer refuses the websocket upgrade, so the dial falls back to SPDY, then echoes each data stream.
func spdyEchoServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") == "websocket" {
			http.Error(w, "websocket not served", http.StatusBadRequest)
			return
		}
		if _, err := streamhttp.Handshake(r, w, []string{"portforward.k8s.io"}); err != nil {
			return
		}
		conn := streamspdy.NewResponseUpgrader().UpgradeResponse(w, r, func(stream streamhttp.Stream, _ <-chan struct{}) error {
			go func() {
				_, _ = io.Copy(stream, stream)
				_ = stream.Close()
			}()
			return nil
		})
		if conn != nil {
			<-conn.CloseChan()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDialPortForwardGoesThroughTheProxy(t *testing.T) {
	apiServer := spdyEchoServer(t)
	proxy, tunnels := connectProxy(t, 0)
	proxyURL, _ := url.Parse(proxy.URL)
	cred := credentialFor(t, apiServer.URL, apiServer)
	cred.Namespace, cred.PodName = "z-env", "app-0"

	streamConn, err := dialPortForwardVia(cred, time.Second, http.ProxyURL(proxyURL))

	require.NoError(t, err)
	defer func() { _ = streamConn.Close() }()
	address := apiServer.Listener.Addr().String()
	assert.Equal(t, []string{address, address}, *tunnels, "the refused websocket upgrade, then the SPDY one")
	headers := http.Header{}
	headers.Set("streamType", "data")
	stream, err := streamConn.CreateStream(headers)
	require.NoError(t, err)
	_, err = stream.Write([]byte("ping"))
	require.NoError(t, err)
	got := make([]byte, 4)
	_, err = io.ReadFull(stream, got)
	require.NoError(t, err)
	assert.Equal(t, "ping", string(got))
}

func TestDialPortForwardStopsOnARejectedToken(t *testing.T) {
	var requests []string
	apiServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"Unauthorized","reason":"Unauthorized","code":401}`))
	}))
	defer apiServer.Close()
	cred := credentialFor(t, apiServer.URL, apiServer)
	cred.Namespace, cred.PodName = "z-env", "app-0"

	_, err := dialPortForwardVia(cred, time.Second, noProxy)

	assert.True(t, refusedByAPIServer(err), "%v", err)
	assert.Equal(t, []string{http.MethodGet}, requests, "no SPDY retry after a 401")
}

func TestDialPortForwardRefusesACredentialWithoutCA(t *testing.T) {
	requests := 0
	apiServer := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
	defer apiServer.Close()
	cred := &credential{token: testToken, APIServerURL: apiServer.URL, Namespace: "z-env", PodName: "app-0"}

	_, err := dialPortForward(cred, time.Second)

	var fb *fallbackError
	require.ErrorAs(t, err, &fb)
	assert.Equal(t, reasonInvalidResponse, fb.reason)
	assert.Zero(t, requests)
}

func TestDialDeadlineNeverCutsAnOpenStream(t *testing.T) {
	apiServer := spdyEchoServer(t)
	cred := credentialFor(t, apiServer.URL, apiServer)
	cred.Namespace, cred.PodName = "z-env", "app-0"

	streamConn, err := dialPortForward(cred, 2*time.Second)
	require.NoError(t, err)
	defer func() { _ = streamConn.Close() }()
	time.Sleep(2500 * time.Millisecond)
	headers := http.Header{}
	headers.Set("streamType", "data")
	stream, err := streamConn.CreateStream(headers)
	require.NoError(t, err)
	_, err = stream.Write([]byte("ping"))
	require.NoError(t, err)
	got := make([]byte, 4)
	_, err = io.ReadFull(stream, got)

	require.NoError(t, err)
	assert.Equal(t, "ping", string(got))
}
