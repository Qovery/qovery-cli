package podaccess

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/url"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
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

// probe opens one TLS connection to the API server, trusting only the credential's CA. A cancelled ctx returns its
// error, never a reason, so an interrupted probe isn't cached.
func probe(ctx context.Context, c *credential) error {
	apiURL, err := url.Parse(c.APIServerURL)
	if err != nil {
		return &fallbackError{reason: reasonInvalidResponse}
	}
	port := apiURL.Port()
	if port == "" {
		port = "443"
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(c.caData)
	dialer := &tls.Dialer{Config: &tls.Config{RootCAs: roots, ServerName: apiURL.Hostname(), MinVersion: tls.VersionTLS12}}
	dialCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	conn, err := dialer.DialContext(dialCtx, "tcp", net.JoinHostPort(apiURL.Hostname(), port))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var verifyErr *tls.CertificateVerificationError
		if errors.As(err, &verifyErr) {
			return &fallbackError{reason: reasonTLSUntrusted}
		}
		return &fallbackError{reason: reasonAPIUnreachable}
	}
	_ = conn.Close()
	return nil
}

// shouldUseSPDY is the websocket-to-SPDY fallback rule of kubectl, except for a 403: SPDY would get it too.
func shouldUseSPDY(err error) bool {
	return (streamhttp.IsUpgradeFailure(err) && !isForbidden(err)) || streamhttp.IsHTTPSProxyError(err)
}

func isForbidden(err error) bool {
	var upgradeErr *streamhttp.UpgradeFailureError
	if errors.As(err, &upgradeErr) {
		err = upgradeErr.Cause
	}
	return apierrors.IsForbidden(err)
}
