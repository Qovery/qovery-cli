package podaccess

import (
	"bufio"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	streamhttp "k8s.io/streaming/pkg/httpstream"
)

func noProxy(*http.Request) (*url.URL, error) { return nil, nil }

// connectProxy is an HTTP CONNECT proxy that records the address of each tunnel, or refuses them with refuse.
func connectProxy(t *testing.T, refuse int) (*httptest.Server, *[]string) {
	t.Helper()
	var tunnels []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tunnels = append(tunnels, r.Host)
		if refuse != 0 || r.Method != http.MethodConnect {
			w.WriteHeader(cmp.Or(refuse, http.StatusMethodNotAllowed))
			return
		}
		target, err := net.Dial("tcp", r.Host)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		client, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			_ = target.Close()
			return
		}
		_, _ = client.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
		go func() { _, _ = io.Copy(target, client); _ = target.Close() }()
		_, _ = io.Copy(client, target)
		_ = client.Close()
	}))
	t.Cleanup(srv.Close)
	return srv, &tunnels
}

func credentialFor(t *testing.T, url string, caOf *httptest.Server) *credential {
	t.Helper()
	ca, err := base64.StdEncoding.DecodeString(testCA(t, caOf))
	require.NoError(t, err)
	return &credential{token: testToken, APIServerURL: url, caData: ca}
}

// otherCA is a CA that didn't sign the httptest certificate, which every httptest TLS server shares.
func otherCA(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "other CA"}, IsCA: true, BasicConstraintsValid: true,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestProbeTrustsOnlyGivenCA(t *testing.T) {
	apiServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer apiServer.Close()
	trusted := credentialFor(t, apiServer.URL, apiServer)
	untrusted := &credential{token: testToken, APIServerURL: apiServer.URL, caData: otherCA(t)}

	assert.NoError(t, probe(context.Background(), trusted), "the environment never proxies 127.0.0.1")

	var fb *fallbackError
	require.ErrorAs(t, probeThrough(context.Background(), untrusted, noProxy), &fb)
	assert.Equal(t, reasonTLSUntrusted, fb.reason)
}

func TestProbeGoesThroughTheProxy(t *testing.T) {
	apiServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer apiServer.Close()
	proxy, tunnels := connectProxy(t, 0)
	proxyURL, _ := url.Parse(proxy.URL)

	err := probeThrough(context.Background(), credentialFor(t, apiServer.URL, apiServer), http.ProxyURL(proxyURL))

	assert.NoError(t, err)
	assert.Equal(t, []string{apiServer.Listener.Addr().String()}, *tunnels)
}

func TestProbeProxyFailureIsNotAboutTheCluster(t *testing.T) {
	apiServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer apiServer.Close()
	proxy, _ := connectProxy(t, http.StatusProxyAuthRequired)
	refusing, _ := url.Parse(proxy.URL)
	socks, _ := url.Parse("socks5://127.0.0.1:1080")

	for name, proxyURL := range map[string]*url.URL{"refusing": refusing, "socks5": socks} {
		err := probeThrough(context.Background(), credentialFor(t, apiServer.URL, apiServer), http.ProxyURL(proxyURL))

		var fb *fallbackError
		require.ErrorAs(t, err, &fb, name)
		assert.Equal(t, reasonProxyFailed, fb.reason, name)
		if name == "socks5" {
			assert.Equal(t, "the CLI can't use a socks5 proxy", fb.message)
		}
	}
	err := probeThrough(context.Background(), credentialFor(t, apiServer.URL, apiServer), http.ProxyURL(refusing))
	var fb *fallbackError
	require.ErrorAs(t, err, &fb)
	assert.Contains(t, fb.message, "407")
}

func TestProbeNeverPrintsTheProxyCredentials(t *testing.T) {
	apiServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer apiServer.Close()
	invalid := func(*http.Request) (*url.URL, error) {
		return nil, errors.New(`invalid proxy address "http://user:s3cret@proxy host:3128": parse error`)
	}

	err := probeThrough(context.Background(), credentialFor(t, apiServer.URL, apiServer), invalid)

	var fb *fallbackError
	require.ErrorAs(t, err, &fb)
	assert.Equal(t, reasonProxyFailed, fb.reason)
	assert.Equal(t, "invalid HTTPS_PROXY", fb.message)
}

func TestProbePastTheTunnelIsAboutTheCluster(t *testing.T) {
	apiServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer apiServer.Close()
	notTLS, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = notTLS.Close() }()
	go func() {
		for {
			conn, err := notTLS.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	proxy, _ := connectProxy(t, 0)
	proxyURL, _ := url.Parse(proxy.URL)
	cases := map[string]struct {
		cred   *credential
		reason string
	}{
		"untrusted": {&credential{APIServerURL: apiServer.URL, caData: otherCA(t)}, reasonTLSUntrusted},
		"no TLS":    {credentialFor(t, "https://"+notTLS.Addr().String(), apiServer), reasonAPIUnreachable},
	}
	for name, c := range cases {
		err := probeThrough(context.Background(), c.cred, http.ProxyURL(proxyURL))

		var fb *fallbackError
		require.ErrorAs(t, err, &fb, name)
		assert.Equal(t, c.reason, fb.reason, name)
	}
}

func TestProbeNeverPrintsWhatTheProxyAnswers(t *testing.T) {
	apiServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer apiServer.Close()
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = echo.Close() }()
	go func() {
		conn, err := echo.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		req, err := http.ReadRequest(bufio.NewReader(conn))
		if err != nil {
			return
		}
		credential := strings.TrimPrefix(req.Header.Get("Proxy-Authorization"), "Basic ")
		_, _ = conn.Write([]byte(credential + "\r\n\r\n"))
	}()
	proxyURL, _ := url.Parse("http://user:s3cret@" + echo.Addr().String())

	err = probeThrough(context.Background(), credentialFor(t, apiServer.URL, apiServer), http.ProxyURL(proxyURL))

	var fb *fallbackError
	require.ErrorAs(t, err, &fb)
	assert.Equal(t, reasonProxyFailed, fb.reason)
	assert.Equal(t, "the proxy's answer to CONNECT is not HTTP", fb.message)
	assert.NotContains(t, fb.message, base64.StdEncoding.EncodeToString([]byte("user:s3cret")))
}

func TestProbeTimesOutAtDialBudget(t *testing.T) {
	apiServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer apiServer.Close()
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = silent.Close() }()
	go func() {
		for {
			conn, err := silent.Accept()
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
		}
	}()
	start := time.Now()

	err = probeThrough(context.Background(), credentialFor(t, "https://"+silent.Addr().String(), apiServer), noProxy)

	var fb *fallbackError
	require.ErrorAs(t, err, &fb)
	assert.Equal(t, reasonAPIUnreachable, fb.reason)
	assert.InDelta(t, probeTimeout.Seconds(), time.Since(start).Seconds(), 1)
}

func TestProbeRefusedConnectionIsUnreachable(t *testing.T) {
	apiServer := httptest.NewTLSServer(http.NotFoundHandler())
	url := apiServer.URL
	apiServer.Close()

	var fb *fallbackError
	require.ErrorAs(t, probeThrough(context.Background(), credentialFor(t, url, apiServer), noProxy), &fb)
	assert.Equal(t, reasonAPIUnreachable, fb.reason)
}

func TestProbeCancelledIsNotAReason(t *testing.T) {
	apiServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer apiServer.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := probeThrough(ctx, credentialFor(t, apiServer.URL, apiServer), noProxy)

	assert.ErrorIs(t, err, context.Canceled)
	var fb *fallbackError
	assert.False(t, errors.As(err, &fb))
}

func TestForbiddenUpgradeNeverFallsBackToSPDY(t *testing.T) {
	forbidden := &streamhttp.UpgradeFailureError{Cause: apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "app-0", errors.New("not pinned"))}
	otherUpgrade := &streamhttp.UpgradeFailureError{Cause: errors.New("websocket: bad handshake")}

	unauthorized := &streamhttp.UpgradeFailureError{Cause: apierrors.NewUnauthorized("token rejected")}

	assert.True(t, isForbidden(forbidden))
	assert.False(t, shouldUseSPDY(forbidden))
	assert.True(t, isUnauthorized(unauthorized))
	assert.False(t, shouldUseSPDY(unauthorized))
	assert.True(t, shouldUseSPDY(otherUpgrade))
	assert.False(t, shouldUseSPDY(errors.New("connection reset")))
}
