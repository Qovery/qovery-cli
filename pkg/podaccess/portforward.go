package podaccess

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/qovery/qovery-client-go"
	corev1 "k8s.io/api/core/v1"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
	streamhttp "k8s.io/streaming/pkg/httpstream"
	streamspdy "k8s.io/streaming/pkg/httpstream/spdy"

	"github.com/qovery/qovery-cli/pkg"
)

const (
	// The server's minimum: short credentials keep the pins of an environment under its cap.
	portForwardSeconds = 600
	dialTimeout        = 10 * time.Second
)

type forwarder struct {
	*direct
	req      issueRequest
	port     uint16
	dial     func(cred *credential) (streamhttp.Connection, error)
	relay    func(net.Conn)
	failures atomic.Int32
	relayAll atomic.Bool
}

// ForwardPortDirect forwards each local connection through the cluster's Kubernetes API with its own credential.
// relay takes a connection the direct path can't carry.
func ForwardPortDirect(req *pkg.PortForwardRequest, relay func(net.Conn)) {
	listener, err := net.Listen("tcp", fmt.Sprintf("localhost:%d", req.LocalPort))
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("Listening on %s => %d\n", listener.Addr().String(), req.Port)
	f := &forwarder{
		direct: newDirect(string(req.ClusterID), &notifier{w: os.Stderr}),
		req:    issueRequest{ServiceID: string(req.ServiceID), Action: qovery.PODACCESSCREDENTIALACTION_PORT_FORWARD, PodName: req.PodName, DurationSeconds: portForwardSeconds},
		port:   req.Port,
		dial:   func(cred *credential) (streamhttp.Connection, error) { return dialPortForward(cred, dialTimeout) },
		relay:  relay,
	}
	for {
		conn, err := listener.Accept()
		if err != nil {
			fmt.Println(err)
			continue
		}
		go f.handle(context.Background(), conn)
	}
}

func (f *forwarder) handle(ctx context.Context, conn net.Conn) {
	if f.relayAll.Load() {
		f.relay(conn)
		return
	}
	cred, err := f.issueReachable(ctx, f.req)
	var streamConn streamhttp.Connection
	if err == nil {
		err = f.retryPinDenial(ctx, cred, func() (dialErr error) {
			streamConn, dialErr = f.dial(cred)
			return dialErr
		})
	}
	if err != nil {
		f.fallBack(conn, err)
		return
	}
	from := conn.RemoteAddr().String()
	fmt.Printf("Connection accepted from %s => %d\n", from, f.port)
	var result forwardResult
	expired, err := f.untilExpiry(ctx, cred, "the connection from "+from, func(ctx context.Context) error {
		result = forwardStreams(ctx, streamConn, f.port, conn)
		return result.err
	})
	_ = streamConn.Close()
	if !expired && err != nil && !result.answered && !result.forwarded {
		f.fallBack(conn, asFallback(err))
		return
	}
	if result.answered {
		f.failures.Store(0)
	}
	_ = conn.Close()
	fmt.Printf("Connection closed from %s => %d\n", from, f.port)
	switch {
	case expired:
		f.notice.say("Direct access credential expired: the connection from %s is closed.", from)
	case result.err != nil:
		f.notice.say("Port-forward connection terminated: %s", printable(result.err.Error()))
	}
}

// fallBack hands one connection to the relay, and every next one after 3 failures in a row or a lasting reason.
// rate_limited is not lasting here: one credential per connection reaches the limit, which frees up within a minute.
func (f *forwarder) fallBack(conn net.Conn, err error) {
	if errors.Is(err, errRefused) {
		f.notice.say("Port-forward connection rejected: check your permissions or run 'qovery auth'")
		_ = conn.Close()
		return
	}
	fallback := asFallback(err)
	lasting := !fallback.retry && fallback.reason != reasonRateLimited
	if lasting || f.failures.Add(1) >= maxDirectFailures {
		if f.relayAll.CompareAndSwap(false, true) {
			f.notice.fallback(fallback)
		}
	} else {
		f.notice.failed(fallback, "using the Qovery relay for this connection")
	}
	f.relay(conn)
}

// dialPortForward opens the port-forward connection within timeout. client-go's dialers take no context, so the
// upgrade request carries a deadline, which bounds the websocket handshake, and the SPDY fallback dials through
// sockets: at the timeout they are closed, which ends a stalled SPDY upgrade, and the dial is waited for.
func dialPortForward(cred *credential, timeout time.Duration) (streamhttp.Connection, error) {
	return dialPortForwardVia(cred, timeout, apiProxy)
}

func dialPortForwardVia(cred *credential, timeout time.Duration, proxy func(*http.Request) (*url.URL, error)) (streamhttp.Connection, error) {
	cfg := restConfig(cred)
	cfg.Proxy = proxy
	cfg.WrapTransport = func(rt http.RoundTripper) http.RoundTripper { return deadlineTransport{rt: rt, timeout: timeout} }
	core, err := corev1client.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	forwardURL := core.RESTClient().Post().Namespace(cred.Namespace).Resource("pods").Name(cred.PodName).SubResource("portforward").URL()
	tunneling, err := portforward.NewSPDYOverWebsocketDialerForStreaming(forwardURL, cfg)
	if err != nil {
		return nil, err
	}
	opened := &sockets{proxy: proxy, stop: make(chan struct{})}
	spdyDialer, err := newSPDYDialer(cfg, forwardURL, opened)
	if err != nil {
		return nil, err
	}
	type dialed struct {
		conn streamhttp.Connection
		err  error
	}
	result := make(chan dialed, 1)
	go func() {
		conn, _, err := portforward.NewFallbackDialerForStreaming(tunneling, spdyDialer, shouldUseSPDY).Dial(portforward.PortForwardProtocolV1Name)
		result <- dialed{conn, err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-result:
		return r.conn, r.err
	case <-timer.C:
		opened.closeAll()
		if r := <-result; r.conn != nil {
			_ = r.conn.Close()
		}
		return nil, &fallbackError{reason: reasonStreamFailed, message: "the API server didn't open the port-forward in time", retry: true}
	}
}

// newSPDYDialer is client-go's SPDY dialer, with its connections opened by sockets and no redirect followed: a
// redirect would carry the bearer token to wherever the API server points.
func newSPDYDialer(cfg *rest.Config, forwardURL *url.URL, opened *sockets) (streamhttp.Dialer, error) {
	tlsConfig, err := rest.TLSConfigFor(cfg)
	if err != nil {
		return nil, err
	}
	// client-go's SPDY dial would skip TLS verification without one.
	if tlsConfig == nil {
		return nil, &fallbackError{reason: reasonInvalidResponse}
	}
	upgrade, err := streamspdy.NewRoundTripperWithConfig(streamspdy.RoundTripperConfig{
		PingPeriod:       5 * time.Second,
		UpgradeTransport: &http.Transport{TLSClientConfig: tlsConfig, DialContext: opened.dial},
	})
	if err != nil {
		return nil, err
	}
	transport, err := rest.HTTPWrappersForConfig(cfg, upgrade)
	if err != nil {
		return nil, err
	}
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client := &http.Client{Transport: transport, CheckRedirect: noRedirect}
	return spdy.NewDialerForStreaming(spdy.NewUpgraderForStreaming(upgrade), client, http.MethodPost, forwardURL), nil
}

// sockets opens the SPDY dial's connections, through the proxy client-go would use, and closes them on stop.
type sockets struct {
	proxy  func(*http.Request) (*url.URL, error)
	mu     sync.Mutex
	conns  []net.Conn
	stop   chan struct{}
	closed bool
}

func (s *sockets) dial(ctx context.Context, _, address string) (net.Conn, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-s.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	proxyURL, err := s.proxy(&http.Request{URL: &url.URL{Scheme: "https", Host: address}})
	var conn net.Conn
	switch {
	case err != nil:
		return nil, errInvalidProxy
	case proxyURL != nil:
		conn, err = dialProxy(ctx, proxyURL, address)
	default:
		conn, err = (&net.Dialer{}).DialContext(ctx, "tcp", address)
	}
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		_ = conn.Close()
		return nil, net.ErrClosed
	}
	s.conns = append(s.conns, conn)
	return conn, nil
}

func (s *sockets) closeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.stop)
	}
	for _, conn := range s.conns {
		_ = conn.Close()
	}
}

type deadlineTransport struct {
	rt      http.RoundTripper
	timeout time.Duration
}

func (d deadlineTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(req.Context(), d.timeout)
	defer cancel()
	return d.rt.RoundTrip(req.WithContext(ctx))
}

// forwardResult is how one forwarded connection ended. The relay may take a connection over only when no byte went
// either way: a request the pod already got would reach it twice.
type forwardResult struct {
	answered  bool
	forwarded bool
	err       error
}

// forwardStreams carries one local connection over its own error and data streams, as client-go's PortForwarder
// does for each connection, which instead shares one credential between connections.
func forwardStreams(ctx context.Context, streamConn streamhttp.Connection, port uint16, conn net.Conn) forwardResult {
	headers := http.Header{}
	headers.Set(corev1.StreamType, corev1.StreamTypeError)
	headers.Set(corev1.PortHeader, strconv.Itoa(int(port)))
	headers.Set(corev1.PortForwardRequestIDHeader, "0")
	errorStream, err := streamConn.CreateStream(headers)
	if err != nil {
		return forwardResult{err: err}
	}
	_ = errorStream.Close()
	remoteError := make(chan []byte, 1)
	go func() {
		message, _ := io.ReadAll(errorStream)
		remoteError <- message
	}()
	headers.Set(corev1.StreamType, corev1.StreamTypeData)
	dataStream, err := streamConn.CreateStream(headers)
	if err != nil {
		return forwardResult{err: err}
	}
	var answered, forwarded, clientClosed atomic.Bool
	var remoteErr error
	remoteDone, localDone, localFailed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		_, remoteErr = io.Copy(movedWriter{w: conn, moved: &answered}, dataStream)
		close(remoteDone)
	}()
	go func() {
		defer close(localDone)
		if _, err := io.Copy(dataStream, movedReader{r: conn, moved: &forwarded}); err != nil {
			close(localFailed)
		} else {
			clientClosed.Store(true)
		}
		_ = dataStream.Close()
	}()
	// The pod's side ending while the client still holds its own is a drop, not a close.
	dropped := false
	select {
	case <-remoteDone:
		dropped = !clientClosed.Load()
	case <-localFailed:
	case <-ctx.Done():
	}
	_ = dataStream.Reset()
	var result forwardResult
	select {
	case message := <-remoteError:
		if len(message) > 0 {
			result.err = errors.New(string(message))
		}
	case <-ctx.Done():
	}
	// Both copies stop before their flags are read, and before the relay may use the connection.
	_ = conn.SetDeadline(time.Now())
	<-remoteDone
	<-localDone
	_ = conn.SetDeadline(time.Time{})
	result.answered, result.forwarded = answered.Load(), forwarded.Load()
	if result.err == nil && dropped && !result.answered && !result.forwarded {
		result.err = cmp.Or(remoteErr, errors.New("the port-forward stream closed before any byte moved"))
	}
	return result
}

type movedWriter struct {
	w     io.Writer
	moved *atomic.Bool
}

func (m movedWriter) Write(p []byte) (int, error) {
	if len(p) > 0 {
		m.moved.Store(true)
	}
	return m.w.Write(p)
}

type movedReader struct {
	r     io.Reader
	moved *atomic.Bool
}

func (m movedReader) Read(p []byte) (int, error) {
	n, err := m.r.Read(p)
	if n > 0 {
		m.moved.Store(true)
	}
	return n, err
}
