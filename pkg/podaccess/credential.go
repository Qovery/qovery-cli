// Package podaccess connects `qovery shell --direct` and `qovery port-forward --direct` to a pod through the
// cluster's Kubernetes API, with a pod access credential from q-core, and falls back to the Qovery relay.
package podaccess

import (
	"cmp"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/qovery/qovery-client-go"

	"github.com/qovery/qovery-cli/utils"
)

const (
	issueTimeout = 15 * time.Second
	maxAnswer    = 300
	// Bounds Retry-After before it becomes a Duration, which a large value overflows.
	maxRetryAfterSeconds = 3600
	// The Date header has a one-second resolution.
	maxLifetime = time.Hour + 2*time.Second
)

// credential is a pod access credential. The token stays in memory: every format verb redacts it.
type credential struct {
	token    string
	caData   []byte
	received time.Time
	// ExpiresAt is q-core's; Deadline is the same instant on the local clock, taken before the request was sent, so
	// neither a skewed laptop clock nor the request's duration can extend it.
	ExpiresAt     time.Time
	Deadline      time.Time
	ID            string
	APIServerURL  string
	Namespace     string
	PodName       string
	ContainerName string
}

func (c credential) String() string {
	return fmt.Sprintf("credential{ID: %s, Pod: %s/%s, ExpiresAt: %s, Token: <redacted>}",
		c.ID, c.Namespace, c.PodName, c.ExpiresAt.Format(time.RFC3339))
}

func (c credential) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, c.String()) }

type issueRequest struct {
	ServiceID       string
	Action          qovery.PodAccessCredentialAction
	PodName         string
	ContainerName   string
	DurationSeconds int32
}

// issuer asks q-core for a credential. Its errors are errRefused or a *fallbackError.
type issuer func(ctx context.Context, req issueRequest) (*credential, error)

// newIssuer takes a new client for each issue, so the Qovery token is refreshed as the relay does per connection.
// Its debug output is off: with --verbose it would dump the response, token included.
func newIssuer(newClient func() (*qovery.APIClient, error), now func() time.Time) issuer {
	return func(ctx context.Context, req issueRequest) (*credential, error) {
		client, err := newClient()
		if errors.Is(err, utils.ErrSignInRequired) {
			return nil, errRefused
		}
		if err != nil {
			return nil, &fallbackError{reason: reasonIssueFailed, retry: true}
		}
		client.GetConfig().Debug = false
		ctx, cancel := context.WithTimeout(ctx, issueTimeout)
		defer cancel()
		body := qovery.NewPodAccessCredentialRequest(req.Action)
		if req.PodName != "" {
			body.SetPodName(req.PodName)
		}
		if req.ContainerName != "" {
			body.SetContainerName(req.ContainerName)
		}
		if req.DurationSeconds > 0 {
			body.SetDurationSeconds(req.DurationSeconds)
		}
		sent := now()
		res, httpRes, err := client.ServiceMainCallsAPI.CreatePodAccessCredential(ctx, req.ServiceID).
			PodAccessCredentialRequest(*body).Execute()
		received := now()
		if err != nil {
			return nil, issueFailure(httpRes, err)
		}
		cred, err := newCredential(res, httpRes, sent, received)
		if err != nil || (req.PodName != "" && cred.PodName != req.PodName) ||
			(req.ContainerName != "" && cred.ContainerName != req.ContainerName) {
			return nil, &fallbackError{reason: reasonInvalidResponse}
		}
		return cred, nil
	}
}

// issueFailure turns a failed issue into a reason to use the relay. 401 and 403 fall back too: q-core's policy filter
// answers a policy API token that doesn't allow this route with a 401 and no body, as for any token it refuses, and
// the right check's 403 has no body either. The relay runs the same checks on its own route and gives the answer.
func issueFailure(res *http.Response, err error) error {
	if res == nil {
		// The transport's error is never printed: with an unparseable HTTPS_PROXY it quotes the proxy URL, password
		// included.
		if strings.Contains(err.Error(), "invalid proxy address") {
			return &fallbackError{reason: reasonProxyFailed, message: errInvalidProxy.Error()}
		}
		return &fallbackError{reason: reasonIssueFailed, retry: true}
	}
	var body qovery.PodAccessCredentialErrorResponse
	var raw []byte
	var apiErr *qovery.GenericOpenAPIError
	if errors.As(err, &apiErr) {
		body, _ = apiErr.Model().(qovery.PodAccessCredentialErrorResponse)
		raw = apiErr.Body()
	}
	switch {
	case res.StatusCode < http.StatusMultipleChoices:
		return &fallbackError{reason: reasonInvalidResponse}
	case res.StatusCode == http.StatusUnauthorized:
		return &fallbackError{reason: reasonUnauthorized, message: qcoreAnswer(res, raw)}
	case res.StatusCode == http.StatusForbidden:
		return &fallbackError{reason: reasonForbidden, message: qcoreAnswer(res, raw)}
	case res.StatusCode == http.StatusNotFound:
		return &fallbackError{reason: reasonRouteAbsent}
	case res.StatusCode == http.StatusTooManyRequests:
		seconds, _ := strconv.Atoi(res.Header.Get("Retry-After"))
		seconds = min(max(seconds, 0), maxRetryAfterSeconds)
		return &fallbackError{reason: reasonRateLimited, message: body.Message, retryAfter: time.Duration(seconds) * time.Second}
	case res.StatusCode == http.StatusConflict && body.Reason != "":
		retry := body.Reason == "agent_timeout" || body.Reason == "agent_error"
		return &fallbackError{reason: body.Reason, message: body.Message, retry: retry}
	}
	return &fallbackError{reason: reasonIssueFailed, message: qcoreAnswer(res, raw), retry: res.StatusCode >= http.StatusInternalServerError}
}

// qcoreAnswer is the status of a q-core error with the detail of its body, a ProblemDetail or a {message}.
func qcoreAnswer(res *http.Response, body []byte) string {
	var problem struct {
		Detail  string `json:"detail"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &problem)
	answer := "q-core answered " + res.Status
	if detail := cmp.Or(problem.Detail, problem.Message); detail != "" {
		answer += ": " + detail
	}
	if runes := []rune(answer); len(runes) > maxAnswer {
		answer = string(runes[:maxAnswer]) + "..."
	}
	return answer
}

func newCredential(res *qovery.PodAccessCredentialResponse, httpRes *http.Response, sent, received time.Time) (*credential, error) {
	invalid := &fallbackError{reason: reasonInvalidResponse}
	if res == nil || httpRes == nil {
		return nil, invalid
	}
	apiURL, err := url.Parse(res.ApiServerUrl)
	if err != nil || apiURL.Scheme != "https" || apiURL.Hostname() == "" {
		return nil, invalid
	}
	ca, err := base64.StdEncoding.DecodeString(res.CertificateAuthorityData)
	if err != nil || !x509.NewCertPool().AppendCertsFromPEM(ca) {
		return nil, invalid
	}
	serverNow, err := http.ParseTime(httpRes.Header.Get("Date"))
	if err != nil {
		return nil, invalid
	}
	lifetime := res.ExpiresAt.Sub(serverNow)
	if res.Token == "" || res.Namespace == "" || res.PodName == "" || lifetime <= 0 || lifetime > maxLifetime {
		return nil, invalid
	}
	return &credential{
		token:         res.Token,
		caData:        ca,
		received:      received,
		ExpiresAt:     res.ExpiresAt,
		Deadline:      sent.Add(lifetime),
		ID:            res.CredentialId,
		APIServerURL:  res.ApiServerUrl,
		Namespace:     res.Namespace,
		PodName:       res.PodName,
		ContainerName: res.ContainerName,
	}, nil
}
