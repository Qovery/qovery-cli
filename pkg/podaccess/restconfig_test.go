package podaccess

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	streamhttp "k8s.io/streaming/pkg/httpstream"
)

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

	assert.NoError(t, probe(context.Background(), trusted))

	var fb *fallbackError
	require.ErrorAs(t, probe(context.Background(), untrusted), &fb)
	assert.Equal(t, reasonTLSUntrusted, fb.reason)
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

	err = probe(context.Background(), credentialFor(t, "https://"+silent.Addr().String(), apiServer))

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
	require.ErrorAs(t, probe(context.Background(), credentialFor(t, url, apiServer)), &fb)
	assert.Equal(t, reasonAPIUnreachable, fb.reason)
}

func TestProbeCancelledIsNotAReason(t *testing.T) {
	apiServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer apiServer.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := probe(ctx, credentialFor(t, apiServer.URL, apiServer))

	assert.ErrorIs(t, err, context.Canceled)
	var fb *fallbackError
	assert.False(t, errors.As(err, &fb))
}

func TestForbiddenUpgradeNeverFallsBackToSPDY(t *testing.T) {
	forbidden := &streamhttp.UpgradeFailureError{Cause: apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "app-0", errors.New("not pinned"))}
	otherUpgrade := &streamhttp.UpgradeFailureError{Cause: errors.New("websocket: bad handshake")}

	assert.True(t, isForbidden(forbidden))
	assert.False(t, shouldUseSPDY(forbidden))
	assert.True(t, shouldUseSPDY(otherUpgrade))
	assert.False(t, shouldUseSPDY(errors.New("connection reset")))
}
