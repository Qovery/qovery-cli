package podaccess

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qovery/qovery-client-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/qovery/qovery-cli/utils"
	"github.com/qovery/qovery-cli/variable"
)

const testToken = "eyJhbGciOiJSUzI1NiJ9.secret-token-value"

var serverDate = time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

// testCA is the PEM certificate of a TLS test server, base64-encoded as q-core sends it.
func testCA(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	return base64.StdEncoding.EncodeToString(certPEM)
}

func createdBody(ca string) map[string]any {
	return map[string]any{
		"token":                      testToken,
		"expires_at":                 serverDate.Add(time.Hour).Format(time.RFC3339),
		"credential_id":              "jti-1",
		"api_server_url":             "https://api.cluster.example:443",
		"certificate_authority_data": ca,
		"cluster_id":                 "cluster-1",
		"namespace":                  "z-env",
		"pod_name":                   "app-0",
		"container_name":             "app",
	}
}

type issueServer struct {
	srv      *httptest.Server
	requests []map[string]any
	auth     []string
	// date is the Date header; nil drops it.
	date []string
	// headers are more response headers.
	headers map[string]string
}

func newIssueServer(t *testing.T, status int, body any) *issueServer {
	t.Helper()
	return newIssueServerFunc(t, func(*http.Request) (int, any) { return status, body })
}

func newIssueServerFunc(t *testing.T, respond func(r *http.Request) (int, any)) *issueServer {
	t.Helper()
	s := &issueServer{date: []string{serverDate.Format(http.TimeFormat)}}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/service/service-1/podAccessCredential", r.URL.Path)
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		s.requests = append(s.requests, req)
		s.auth = append(s.auth, r.Header.Get("Authorization"))
		status, body := respond(r)
		w.Header().Set("Content-Type", "application/json")
		w.Header()["Date"] = s.date
		for name, value := range s.headers {
			w.Header().Set(name, value)
		}
		w.WriteHeader(status)
		if body != nil {
			_ = json.NewEncoder(w).Encode(body)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *issueServer) client(token string) *qovery.APIClient {
	conf := qovery.NewConfiguration()
	conf.Servers = qovery.ServerConfigurations{{URL: s.srv.URL}}
	conf.DefaultHeader["Authorization"] = "Token " + token
	return qovery.NewAPIClient(conf)
}

func issueWith(t *testing.T, s *issueServer, now time.Time, req issueRequest) (*credential, error) {
	t.Helper()
	newClient := func() (*qovery.APIClient, error) { return s.client("qovery-api-token"), nil }
	return newIssuer(newClient, func() time.Time { return now })(context.Background(), req)
}

func shellIssue() issueRequest {
	return issueRequest{ServiceID: "service-1", Action: qovery.PODACCESSCREDENTIALACTION_SHELL, PodName: "app-0", ContainerName: "app"}
}

func TestIssueMapsCreatedResponse(t *testing.T) {
	apiServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer apiServer.Close()
	s := newIssueServer(t, http.StatusCreated, createdBody(testCA(t, apiServer)))

	cred, err := issueWith(t, s, serverDate, shellIssue())

	require.NoError(t, err)
	assert.Equal(t, testToken, cred.token)
	assert.Equal(t, "jti-1", cred.ID)
	assert.Equal(t, "https://api.cluster.example:443", cred.APIServerURL)
	assert.Equal(t, "z-env", cred.Namespace)
	assert.Equal(t, "app-0", cred.PodName)
	assert.Equal(t, "app", cred.ContainerName)
	assert.Equal(t, serverDate.Add(time.Hour), cred.Deadline)
	assert.Contains(t, string(cred.caData), "BEGIN CERTIFICATE")
	require.Len(t, s.requests, 1)
	assert.Equal(t, map[string]any{"action": "SHELL", "pod_name": "app-0", "container_name": "app"}, s.requests[0])
}

func TestIssueKeepsUnknownConflictReason(t *testing.T) {
	for reason, retry := range map[string]bool{"a_reason_of_tomorrow": false, "environment_not_ready": false, "agent_timeout": true, "agent_error": true} {
		s := newIssueServer(t, http.StatusConflict, map[string]string{"reason": reason, "message": "Redeploy the environment once."})

		_, err := issueWith(t, s, serverDate, shellIssue())

		var fb *fallbackError
		require.ErrorAs(t, err, &fb)
		assert.Equal(t, reason, fb.reason)
		assert.Equal(t, "Redeploy the environment once.", fb.message)
		assert.Equal(t, retry, fb.retry, reason)
	}
}

func TestIssueRouteAbsentIsFallback(t *testing.T) {
	for status, reason := range map[int]string{
		http.StatusNotFound:        reasonRouteAbsent,
		http.StatusTooManyRequests: reasonRateLimited,
	} {
		s := newIssueServer(t, status, map[string]string{"reason": "rate_limited", "message": "m"})

		_, err := issueWith(t, s, serverDate, shellIssue())

		var fb *fallbackError
		require.ErrorAs(t, err, &fb, status)
		assert.Equal(t, reason, fb.reason, status)
		assert.False(t, fb.retry, status)
	}
}

func TestIssueRateLimitKeepsRetryAfter(t *testing.T) {
	for header, want := range map[string]time.Duration{"30": 30 * time.Second, "": 0, "soon": 0, "-5": 0, "99999999999999": time.Hour} {
		s := newIssueServerFunc(t, func(*http.Request) (int, any) {
			return http.StatusTooManyRequests, map[string]string{"reason": "rate_limited", "message": "Too many credentials"}
		})
		s.headers = map[string]string{"Retry-After": header}

		_, err := issueWith(t, s, serverDate, shellIssue())

		var fb *fallbackError
		require.ErrorAs(t, err, &fb, header)
		assert.Equal(t, reasonRateLimited, fb.reason, header)
		assert.Equal(t, want, fb.retryAfter, header)
	}
}

func TestIssueErrorShowsQCoreStatusAndDetail(t *testing.T) {
	cases := []struct {
		status  int
		body    any
		reason  string
		message string
		retry   bool
	}{
		{http.StatusBadRequest, map[string]string{"detail": "Invalid pod access credential request"}, reasonIssueFailed, "q-core answered 400 Bad Request: Invalid pod access credential request", false},
		{http.StatusInternalServerError, map[string]string{"detail": "Audit failed"}, reasonIssueFailed, "q-core answered 500 Internal Server Error: Audit failed", true},
		{http.StatusBadGateway, nil, reasonIssueFailed, "q-core answered 502 Bad Gateway", true},
		{http.StatusUnauthorized, nil, reasonUnauthorized, "q-core answered 401 Unauthorized", false},
		{http.StatusForbidden, nil, reasonForbidden, "q-core answered 403 Forbidden", false},
		{http.StatusBadRequest, map[string]string{"message": strings.Repeat("x", 400)}, reasonIssueFailed, "q-core answered 400 Bad Request: " + strings.Repeat("x", maxAnswer-len("q-core answered 400 Bad Request: ")) + "...", false},
	}
	for _, c := range cases {
		s := newIssueServer(t, c.status, c.body)

		_, err := issueWith(t, s, serverDate, shellIssue())

		var fb *fallbackError
		require.ErrorAs(t, err, &fb, c.status)
		assert.Equal(t, c.reason, fb.reason, c.status)
		assert.Equal(t, c.message, fb.message, c.status)
		assert.Equal(t, c.retry, fb.retry, c.status)
	}
}

func TestIssueTakesAFreshTokenForEachIssue(t *testing.T) {
	apiServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer apiServer.Close()
	s := newIssueServerFunc(t, func(r *http.Request) (int, any) {
		if r.Header.Get("Authorization") == "Token expired" {
			return http.StatusUnauthorized, nil
		}
		return http.StatusCreated, createdBody(testCA(t, apiServer))
	})
	tokens := []string{"expired", "refreshed"}
	newClient := func() (*qovery.APIClient, error) {
		token := tokens[0]
		tokens = tokens[1:]
		return s.client(token), nil
	}
	issue := newIssuer(newClient, func() time.Time { return serverDate })

	_, first := issue(context.Background(), shellIssue())
	_, second := issue(context.Background(), shellIssue())

	var fb *fallbackError
	require.ErrorAs(t, first, &fb)
	assert.Equal(t, reasonUnauthorized, fb.reason)
	assert.NoError(t, second)
	assert.Equal(t, []string{"Token expired", "Token refreshed"}, s.auth)
}

func TestIssueSignedOutIsRefusal(t *testing.T) {
	newClient := func() (*qovery.APIClient, error) {
		return nil, fmt.Errorf("could not reauthenticate automatically. Please, %w. ", utils.ErrSignInRequired)
	}

	_, err := newIssuer(newClient, time.Now)(context.Background(), shellIssue())

	assert.ErrorIs(t, err, errRefused)
}

func TestIssueNeverPrintsTheProxyPassword(t *testing.T) {
	proxyErr := fmt.Errorf("invalid proxy address %q: %v", "http://user:s3cret@proxy host:3128", errors.New("invalid character"))
	conf := qovery.NewConfiguration()
	conf.HTTPClient = &http.Client{Transport: &http.Transport{Proxy: func(*http.Request) (*url.URL, error) { return nil, proxyErr }}}
	newClient := func() (*qovery.APIClient, error) { return qovery.NewAPIClient(conf), nil }

	_, err := newIssuer(newClient, time.Now)(context.Background(), shellIssue())

	var fb *fallbackError
	require.ErrorAs(t, err, &fb)
	assert.Equal(t, reasonProxyFailed, fb.reason)
	assert.Equal(t, "invalid HTTPS_PROXY", fb.message)
}

func TestIssueTransportErrorIsNotPrinted(t *testing.T) {
	s := newIssueServer(t, http.StatusCreated, nil)
	s.srv.Close()

	_, err := issueWith(t, s, serverDate, shellIssue())

	var fb *fallbackError
	require.ErrorAs(t, err, &fb)
	assert.Equal(t, reasonIssueFailed, fb.reason)
	assert.Empty(t, fb.message)
	assert.True(t, fb.retry)
}

func TestIssueVerboseNeverPrintsToken(t *testing.T) {
	apiServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer apiServer.Close()
	s := newIssueServer(t, http.StatusCreated, createdBody(testCA(t, apiServer)))
	t.Setenv("QOVERY_API_URL", s.srv.URL)
	variable.Verbose = true
	defer func() { variable.Verbose = false }()
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	client := utils.GetQoveryClient("Token", "qovery-api-token")
	require.True(t, client.GetConfig().Debug)
	newClient := func() (*qovery.APIClient, error) { return client, nil }

	stdout := captureStdout(t, func() {
		_, err := newIssuer(newClient, time.Now)(context.Background(), shellIssue())
		require.NoError(t, err)
	})

	assert.NotContains(t, logs.String(), testToken)
	assert.NotContains(t, stdout, testToken)
}

func TestCredentialFormattingRedactsToken(t *testing.T) {
	cred := &credential{token: testToken, ID: "jti-1", Namespace: "z-env", PodName: "app-0"}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		assert.NotContains(t, fmt.Sprintf(verb, cred), testToken, verb)
		assert.NotContains(t, fmt.Sprintf(verb, *cred), testToken, verb)
		assert.NotContains(t, fmt.Sprintf(verb, restConfig(cred)), testToken, verb)
	}
	assert.Contains(t, fmt.Sprint(cred), "jti-1")
	assert.False(t, restConfig(cred).Insecure)
}

func TestIssueRejectsHTTPURLOrMissingCA(t *testing.T) {
	apiServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer apiServer.Close()
	ca := testCA(t, apiServer)
	body := func(change func(map[string]any)) func(*issueServer) any {
		return func(*issueServer) any {
			b := createdBody(ca)
			change(b)
			return b
		}
	}
	cases := map[string]func(*issueServer) any{
		"http URL": body(func(b map[string]any) { b["api_server_url"] = "http://api.cluster.example" }),
		"no CA":    body(func(b map[string]any) { b["certificate_authority_data"] = "" }),
		"CA not PEM": body(func(b map[string]any) {
			b["certificate_authority_data"] = base64.StdEncoding.EncodeToString([]byte("nope"))
		}),
		"over one hour":   body(func(b map[string]any) { b["expires_at"] = serverDate.Add(time.Hour + time.Minute).Format(time.RFC3339) }),
		"already expired": body(func(b map[string]any) { b["expires_at"] = serverDate.Add(-time.Second).Format(time.RFC3339) }),
		"no token":        body(func(b map[string]any) { b["token"] = "" }),
		"other pod":       body(func(b map[string]any) { b["pod_name"] = "app-1" }),
		"no host":         body(func(b map[string]any) { b["api_server_url"] = "https://:443" }),
		"other container": body(func(b map[string]any) { b["container_name"] = "sidecar" }),
		"no body":         func(*issueServer) any { return nil },
		"body not JSON":   func(*issueServer) any { return "nope" },
		"no Date":         func(s *issueServer) any { s.date = nil; return createdBody(ca) },
		"Date not a date": func(s *issueServer) any { s.date = []string{"yesterday"}; return createdBody(ca) },
	}
	for name, respond := range cases {
		var s *issueServer
		s = newIssueServerFunc(t, func(*http.Request) (int, any) { return http.StatusCreated, respond(s) })

		_, err := issueWith(t, s, serverDate, shellIssue())

		var fb *fallbackError
		require.ErrorAs(t, err, &fb, name)
		assert.Equal(t, reasonInvalidResponse, fb.reason, name)
	}
}

func TestExpiryDeadlineStartsBeforeTheRequest(t *testing.T) {
	apiServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer apiServer.Close()
	s := newIssueServer(t, http.StatusCreated, createdBody(testCA(t, apiServer)))
	clock := []time.Time{serverDate, serverDate.Add(5 * time.Second)}
	now := func() time.Time {
		t := clock[0]
		clock = clock[1:]
		return t
	}
	newClient := func() (*qovery.APIClient, error) { return s.client("qovery-api-token"), nil }

	cred, err := newIssuer(newClient, now)(context.Background(), shellIssue())

	require.NoError(t, err)
	assert.Equal(t, serverDate.Add(time.Hour), cred.Deadline)
	assert.Equal(t, serverDate.Add(5*time.Second), cred.received)
}

func TestExpiryDeadlineIgnoresClockSkew(t *testing.T) {
	apiServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer apiServer.Close()
	body := createdBody(testCA(t, apiServer))
	body["expires_at"] = serverDate.Add(59 * time.Minute).Format(time.RFC3339)
	s := newIssueServer(t, http.StatusCreated, body)
	laptopNow := serverDate.Add(-2 * time.Hour)

	cred, err := issueWith(t, s, laptopNow, shellIssue())

	require.NoError(t, err)
	assert.Equal(t, laptopNow.Add(59*time.Minute), cred.Deadline)
}

func captureStdout(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	stdout := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = stdout }()
	f()
	require.NoError(t, w.Close())
	out, err := io.ReadAll(r)
	require.NoError(t, err)
	return strings.TrimSpace(string(out))
}
