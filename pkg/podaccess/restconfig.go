package podaccess

import (
	"bufio"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	utilnet "k8s.io/apimachinery/pkg/util/net"
	"k8s.io/client-go/rest"
	streamhttp "k8s.io/streaming/pkg/httpstream"
)

const probeTimeout = 3 * time.Second

// restConfig keeps the credential in memory: no kubeconfig file, no exec provider, TLS always verified.
func restConfig(c *credential) *rest.Config {
	return &rest.Config{
		Host:            c.APIServerURL,
		BearerToken:     c.token,
		TLSClientConfig: rest.TLSClientConfig{CAData: c.caData},
	}
}

// apiProxy is the proxy rule of client-go's websocket dialer: the environment's proxy, with CIDRs in NO_PROXY.
var apiProxy = utilnet.NewProxierWithNoProxyCIDR(http.ProxyFromEnvironment)

// errInvalidProxy stands for the proxy rule's own error, which quotes the proxy URL, credentials included.
var errInvalidProxy = errors.New("invalid HTTPS_PROXY")

func probe(ctx context.Context, c *credential) error {
	return probeThrough(ctx, c, apiProxy)
}

// probeThrough opens one TLS connection to the API server, through the proxy client-go would use, trusting only the
// credential's CA. A cancelled ctx returns its error, and a failure to set up the proxy's tunnel is proxy_failed:
// neither says anything about the cluster, so neither is cached. Past the tunnel, failures are the cluster's.
func probeThrough(ctx context.Context, c *credential, proxy func(*http.Request) (*url.URL, error)) error {
	apiURL, err := url.Parse(c.APIServerURL)
	if err != nil {
		return &fallbackError{reason: reasonInvalidResponse}
	}
	address := net.JoinHostPort(apiURL.Hostname(), cmp.Or(apiURL.Port(), "443"))
	proxyURL, err := proxy(&http.Request{URL: apiURL})
	if err != nil {
		return &fallbackError{reason: reasonProxyFailed, message: errInvalidProxy.Error()}
	}
	dialCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	var conn net.Conn
	if proxyURL != nil {
		conn, err = dialProxy(dialCtx, proxyURL, address)
		if err != nil && ctx.Err() == nil {
			return &fallbackError{reason: reasonProxyFailed, message: printable(err.Error())}
		}
	} else {
		conn, err = (&net.Dialer{}).DialContext(dialCtx, "tcp", address)
	}
	if err == nil {
		defer func() { _ = conn.Close() }()
		roots := x509.NewCertPool()
		roots.AppendCertsFromPEM(c.caData)
		err = tls.Client(conn, &tls.Config{RootCAs: roots, ServerName: apiURL.Hostname(), MinVersion: tls.VersionTLS12}).HandshakeContext(dialCtx)
	}
	var verifyErr *tls.CertificateVerificationError
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.As(err, &verifyErr):
		return &fallbackError{reason: reasonTLSUntrusted}
	}
	return &fallbackError{reason: reasonAPIUnreachable}
}

// dialProxy opens a tunnel to address through an HTTP CONNECT proxy, with the proxy URL's credentials. Its errors are
// fixed texts: the underlying ones can quote the proxy's answer, which may echo the Proxy-Authorization it was sent.
func dialProxy(ctx context.Context, proxyURL *url.URL, address string) (net.Conn, error) {
	var conn net.Conn
	var err error
	switch proxyURL.Scheme {
	case "http":
		conn, err = (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(proxyURL.Hostname(), cmp.Or(proxyURL.Port(), "80")))
	case "https":
		conn, err = (&tls.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(proxyURL.Hostname(), cmp.Or(proxyURL.Port(), "443")))
	default:
		return nil, fmt.Errorf("the CLI can't use a %s proxy", proxyURL.Scheme)
	}
	if err != nil {
		return nil, fmt.Errorf("the proxy at %s can't be reached", proxyURL.Host)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	connect := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: address}, Host: address, Header: http.Header{}}
	if user := proxyURL.User; user != nil {
		password, _ := user.Password()
		connect.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user.Username()+":"+password)))
	}
	if err := connect.Write(conn); err != nil {
		_ = conn.Close()
		return nil, errors.New("the proxy closed the connection")
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), connect)
	switch {
	case err != nil:
		err = errors.New("the proxy's answer to CONNECT is not HTTP")
	case res.StatusCode != http.StatusOK:
		err = fmt.Errorf("the proxy answered %d", res.StatusCode)
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

// shouldUseSPDY is the websocket-to-SPDY fallback rule of kubectl, except for a 401 or a 403: SPDY would get it too,
// as an untyped error that hides why the credential was refused.
func shouldUseSPDY(err error) bool {
	return (streamhttp.IsUpgradeFailure(err) && !isForbidden(err) && !isUnauthorized(err)) || streamhttp.IsHTTPSProxyError(err)
}

func isForbidden(err error) bool {
	return apierrors.IsForbidden(upgradeCause(err))
}

func isUnauthorized(err error) bool {
	return apierrors.IsUnauthorized(upgradeCause(err))
}

func upgradeCause(err error) error {
	var upgradeErr *streamhttp.UpgradeFailureError
	if errors.As(err, &upgradeErr) {
		return upgradeErr.Cause
	}
	return err
}
