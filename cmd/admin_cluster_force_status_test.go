package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const forceStatusClusterID = "11111111-1111-1111-1111-111111111111"

const forceStatusPreviewBody = `{
  "cluster_id": "11111111-1111-1111-1111-111111111111",
  "cluster_name": "production",
  "organization_id": "22222222-2222-2222-2222-222222222222",
  "organization_name": "acme",
  "deployment_id": "33333333-3333-3333-3333-333333333333",
  "current_status": "DEPLOYING",
  "desired_status": "RUNNING",
  "is_dry_run": false,
  "operation": "CLUSTER",
  "is_cluster_deployed": %t,
  "dispatched": true,
  "last_activity_at": "2026-12-29T07:00:00Z",
  "allowed_after": "2026-12-29T08:10:00Z",
  "would_write": "FAILED",
  "replay_steps": [],
  "refusals": %s
}`

type forceStatusRequest struct {
	method string
	path   string
	query  string
	body   string
	auth   string
}

type forceStatusServer struct {
	mutex    sync.Mutex
	requests []forceStatusRequest
}

func (s *forceStatusServer) record(request *http.Request) {
	body, _ := io.ReadAll(request.Body)
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.requests = append(s.requests, forceStatusRequest{
		method: request.Method,
		path:   request.URL.Path,
		query:  request.URL.RawQuery,
		body:   string(body),
		auth:   request.Header.Get("Authorization"),
	})
}

func (s *forceStatusServer) posts() []forceStatusRequest {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	var posts []forceStatusRequest
	for _, request := range s.requests {
		if request.method == http.MethodPost {
			posts = append(posts, request)
		}
	}
	return posts
}

func newForceStatusTestServer(t *testing.T, previewStatus int, previewBody string, postStatus int, postBody string) (*forceStatusServer, forceClusterStatusAPI) {
	t.Helper()
	recorder := &forceStatusServer{}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		recorder.record(request)
		if request.URL.Path != "/cluster/"+forceStatusClusterID+"/forceStatus" {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		switch request.Method {
		case http.MethodGet:
			writer.WriteHeader(previewStatus)
			_, _ = fmt.Fprint(writer, previewBody)
		case http.MethodPost:
			writer.Header().Set("Content-Type", "application/problem+json")
			writer.WriteHeader(postStatus)
			_, _ = fmt.Fprint(writer, postBody)
		}
	}))
	t.Cleanup(server.Close)
	return recorder, forceClusterStatusAPI{adminURL: server.URL + "/", authorization: "Bearer secret-token", httpClient: server.Client()}
}

func mustForceStatusInput(t *testing.T, status string, reason string) forceClusterStatusInput {
	t.Helper()
	input, err := newForceClusterStatusInput(forceStatusClusterID, status, reason)
	if err != nil {
		t.Fatal(err)
	}
	return input
}

func TestNewForceClusterStatusInputRefusesBadInput(t *testing.T) {
	cases := []struct {
		name      string
		clusterID string
		status    string
		reason    string
		error     string
	}{
		{"not a uuid", "cluster-1", "FAILED", "stuck", `invalid --cluster-id "cluster-1": expected a UUID`},
		{"uuid with a path", forceStatusClusterID + "/../x", "FAILED", "stuck", "expected a UUID"},
		{"uuid in braces", "{" + forceStatusClusterID + "}", "FAILED", "stuck", "expected a UUID"},
		{"lowercase status", forceStatusClusterID, "failed", "stuck", `invalid --status "failed": expected RUNNING or FAILED`},
		{"other status", forceStatusClusterID, "STOPPED", "stuck", "expected RUNNING or FAILED"},
		{"empty reason", forceStatusClusterID, "FAILED", "", "--reason is required"},
		{"blank reason", forceStatusClusterID, "RUNNING", " \t ", "--reason is required"},
		{"long reason", forceStatusClusterID, "FAILED", strings.Repeat("é", 501), "--reason is too long: 501 characters, at most 500"},
		{"long reason in UTF-16 units", forceStatusClusterID, "FAILED", strings.Repeat("🚀", 251), "--reason is too long: 502 characters, at most 500"},
		{"line feed", forceStatusClusterID, "FAILED", "first\nsecond", "--reason must be one line"},
		{"carriage return", forceStatusClusterID, "FAILED", "first\rsecond", "--reason must be one line"},
		{"escape", forceStatusClusterID, "FAILED", "red \x1b[31m", "--reason must be one line"},
		{"tab", forceStatusClusterID, "RUNNING", "first\tsecond", "without control or hidden characters"},
		{"bidi override", forceStatusClusterID, "FAILED", "stuck \u202egnp.exe", "without control or hidden characters"},
		{"only a zero-width space", forceStatusClusterID, "FAILED", "\u200b", "without control or hidden characters"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := newForceClusterStatusInput(testCase.clusterID, testCase.status, testCase.reason)
			if err == nil || !strings.Contains(err.Error(), testCase.error) {
				t.Fatalf("expected an error containing %q, got %v", testCase.error, err)
			}
		})
	}
}

func TestNewForceClusterStatusInputTrimsTheReason(t *testing.T) {
	for _, status := range []string{"RUNNING", "FAILED"} {
		for _, reason := range []string{strings.Repeat("é", 500), strings.Repeat("🚀", 250)} {
			input, err := newForceClusterStatusInput(strings.ToUpper(forceStatusClusterID), status, "  "+reason+"\n")
			if err != nil {
				t.Fatalf("%s: %v", status, err)
			}
			if input.status != status || input.reason != reason {
				t.Fatalf("unexpected input %#v", input)
			}
		}
	}
}

func TestNewForceClusterStatusInputRefusesEveryHiddenCharacter(t *testing.T) {
	ranges := [][2]rune{{0x00, 0x1F}, {0x7F, 0x9F}, {0x200B, 0x200F}, {0x202A, 0x202E}, {0x2060, 0x2064}, {0x2066, 0x2069}, {0xFEFF, 0xFEFF}}
	for _, bounds := range ranges {
		for r := bounds[0]; r <= bounds[1]; r++ {
			_, err := newForceClusterStatusInput(forceStatusClusterID, "FAILED", "stuck"+string(r)+"cluster")
			if err == nil || err.Error() != "--reason must be one line, without control or hidden characters" {
				t.Errorf("U+%04X must be refused, got %v", r, err)
			}
		}
	}
	for _, r := range []rune{' ', '~', 0xA0, 'é', 0x200A, 0x2010, 0x202F, 0x205F, 0x2065, 0x206A, 0x1F680} {
		if _, err := newForceClusterStatusInput(forceStatusClusterID, "FAILED", "stuck"+string(r)+"cluster"); err != nil {
			t.Errorf("U+%04X must be accepted, got %v", r, err)
		}
	}
}

func TestForceClusterStatusStopsOnRefusals(t *testing.T) {
	refusals := `[{"code": "RECENT_ACTIVITY", "message": "The latest deployment may still be running."}, {"code": "RUNNING_NOT_DEPLOYING", "message": "Not deploying."}]`
	recorder, api := newForceStatusTestServer(t, http.StatusOK, fmt.Sprintf(forceStatusPreviewBody, true, refusals), http.StatusOK, "{}")
	var out bytes.Buffer
	confirmed := false

	err := forceClusterStatus(context.Background(), api, mustForceStatusInput(t, "RUNNING", "stuck"), &out, func() bool {
		confirmed = true
		return true
	})

	if err == nil || err.Error() != "the status of cluster "+forceStatusClusterID+" was not forced" {
		t.Fatalf("expected a refusal error, got %v", err)
	}
	if confirmed {
		t.Fatal("a refused preview must not ask for confirmation")
	}
	if posts := recorder.posts(); len(posts) != 0 {
		t.Fatalf("a refused preview must not POST, got %#v", posts)
	}
	for _, expected := range []string{
		"- RECENT_ACTIVITY: The latest deployment may still be running.\n",
		"- RUNNING_NOT_DEPLOYING: Not deploying.\n",
		"Cluster:             production (" + forceStatusClusterID + ")\n",
		"Organization:        acme (22222222-2222-2222-2222-222222222222)\n",
	} {
		if !strings.Contains(out.String(), expected) {
			t.Fatalf("missing %q in output:\n%s", expected, out.String())
		}
	}
	if recorder.requests[0].query != "status=RUNNING" {
		t.Fatalf("unexpected preview query %q", recorder.requests[0].query)
	}
}

func TestForceClusterStatusPostsTheJSONBodyAfterConfirmation(t *testing.T) {
	for _, deployed := range []bool{true, false} {
		t.Run(fmt.Sprintf("deployed=%t", deployed), func(t *testing.T) {
			result := `{"cluster_id": "11111111-1111-1111-1111-111111111111", "organization_id": "22222222-2222-2222-2222-222222222222",
"deployment_id": "33333333-3333-3333-3333-333333333333", "previous_status": "DEPLOYING", "status_written": "FAILED", "replayed_steps": []}`
			recorder, api := newForceStatusTestServer(t, http.StatusOK, fmt.Sprintf(forceStatusPreviewBody, deployed, "[]"), http.StatusOK, result)
			var out bytes.Buffer
			reason := `engine "OOM" <killed> & retried, déploiement 🚀`

			err := forceClusterStatus(context.Background(), api, mustForceStatusInput(t, "FAILED", reason), &out, func() bool { return true })
			if err != nil {
				t.Fatal(err)
			}

			posts := recorder.posts()
			if len(posts) != 1 {
				t.Fatalf("expected one POST, got %#v", posts)
			}
			var body map[string]string
			if err := json.Unmarshal([]byte(posts[0].body), &body); err != nil {
				t.Fatalf("POST body is not JSON: %v (%s)", err, posts[0].body)
			}
			if len(body) != 2 || body["status"] != "FAILED" || body["reason"] != reason {
				t.Fatalf("unexpected POST body %s", posts[0].body)
			}
			if posts[0].auth != "Bearer secret-token" || strings.Contains(posts[0].query, "reason") {
				t.Fatalf("unexpected POST %#v", posts[0])
			}
			output := out.String()
			if strings.Contains(output, "secret-token") {
				t.Fatal("the token must never be printed")
			}
			for _, expected := range []string{
				"Reason:              " + reason + "\n",
				"customer's audit log",
				"Status written: FAILED (was DEPLOYING) on deployment 33333333-3333-3333-3333-333333333333\n",
				"Next step: qovery admin cluster deploy -f ClusterId=" + forceStatusClusterID + " -f CurrentStatus=DEPLOYMENT_ERROR --disable-dry-run\n",
			} {
				if !strings.Contains(output, expected) {
					t.Fatalf("missing %q in output:\n%s", expected, output)
				}
			}
			neverDeployedWarning := strings.Contains(output, "delete-cluster-undeployed-in-error")
			if neverDeployedWarning == deployed {
				t.Fatalf("never-deployed warning shown=%t for deployed=%t:\n%s", neverDeployedWarning, deployed, output)
			}
		})
	}
}

func TestForceClusterStatusRunningOnANeverDeployedClusterHasNoDeletionWarning(t *testing.T) {
	result := `{"deployment_id": "33333333-3333-3333-3333-333333333333", "previous_status": "DEPLOYING", "status_written": "RUNNING", "replayed_steps": ["RELEASE_QUEUED_DEPLOYMENTS"]}`
	_, api := newForceStatusTestServer(t, http.StatusOK, fmt.Sprintf(forceStatusPreviewBody, false, "[]"), http.StatusOK, result)
	var out bytes.Buffer

	if err := forceClusterStatus(context.Background(), api, mustForceStatusInput(t, "RUNNING", "succeeded per engine logs"), &out, func() bool { return true }); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "delete-cluster-undeployed-in-error") {
		t.Fatalf("RUNNING must not warn about the deletion of undeployed clusters:\n%s", out.String())
	}
	for _, expected := range []string{"Steps run: RELEASE_QUEUED_DEPLOYMENTS\n", "-f CurrentStatus=DEPLOYED "} {
		if !strings.Contains(out.String(), expected) {
			t.Fatalf("missing %q in output:\n%s", expected, out.String())
		}
	}
}

func TestForceClusterStatusDoesNotPostWithoutConfirmation(t *testing.T) {
	recorder, api := newForceStatusTestServer(t, http.StatusOK, fmt.Sprintf(forceStatusPreviewBody, true, "[]"), http.StatusOK, "{}")
	var out bytes.Buffer

	if err := forceClusterStatus(context.Background(), api, mustForceStatusInput(t, "FAILED", "stuck"), &out, func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	if posts := recorder.posts(); len(posts) != 0 {
		t.Fatalf("expected no POST, got %#v", posts)
	}
	if !strings.HasSuffix(out.String(), "Exiting: Validation failed\n") {
		t.Fatalf("unexpected output:\n%s", out.String())
	}
}

func TestForceClusterStatusSurfacesTheServerMessage(t *testing.T) {
	problem := `{"type": "about:blank", "title": "Conflict", "status": 409, "detail": "The deployment changed: read the preview again.", "instance": "/admin/cluster/x/forceStatus"}`
	cases := []struct {
		name          string
		previewStatus int
		previewBody   string
		postStatus    int
		postBody      string
		error         string
	}{
		{"preview 404 problem", http.StatusNotFound, `{"detail": "Cluster not found"}`, http.StatusOK, "{}", "force-status preview API returned 404 Not Found: Cluster not found"},
		{"preview 403 plain body", http.StatusForbidden, " forbidden \n", http.StatusOK, "{}", "force-status preview API returned 403 Forbidden: forbidden"},
		{"preview 403 empty body", http.StatusForbidden, "", http.StatusOK, "{}", "force-status preview API returned 403 Forbidden: this command needs a Qovery admin account"},
		{"preview 401 empty body", http.StatusUnauthorized, "", http.StatusOK, "{}", `force-status preview API returned 401 Unauthorized: log in again with "qovery auth"`},
		{"post 404 empty body", http.StatusOK, fmt.Sprintf(forceStatusPreviewBody, true, "[]"), http.StatusNotFound, "", "force-status API returned 404 Not Found: "},
		{"post 409 problem", http.StatusOK, fmt.Sprintf(forceStatusPreviewBody, true, "[]"), http.StatusConflict, problem, "force-status API returned 409 Conflict: The deployment changed: read the preview again."},
		{"post 500 problem without detail", http.StatusOK, fmt.Sprintf(forceStatusPreviewBody, true, "[]"), http.StatusInternalServerError, `{"status": 500}`, `force-status API returned 500 Internal Server Error: {"status": 500}`},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, api := newForceStatusTestServer(t, testCase.previewStatus, testCase.previewBody, testCase.postStatus, testCase.postBody)
			var out bytes.Buffer
			err := forceClusterStatus(context.Background(), api, mustForceStatusInput(t, "FAILED", "stuck"), &out, func() bool { return true })
			if err == nil || err.Error() != testCase.error {
				t.Fatalf("expected %q, got %v", testCase.error, err)
			}
			if strings.Contains(err.Error()+out.String(), "secret-token") {
				t.Fatal("the token must never be printed")
			}
		})
	}
}

func TestForceClusterStatusWarnsWhenQueuedDeploymentsWereNotReleased(t *testing.T) {
	previewWithRelease := strings.Replace(fmt.Sprintf(forceStatusPreviewBody, true, "[]"), `"replay_steps": []`, `"replay_steps": ["RELEASE_QUEUED_DEPLOYMENTS"]`, 1)
	warning := "Warning: the queued environment deployments of this cluster were not released."
	cases := []struct {
		name          string
		previewBody   string
		replayedSteps string
		warned        bool
	}{
		{"release planned and not run", previewWithRelease, `[]`, true},
		{"release planned and run", previewWithRelease, `["RELEASE_QUEUED_DEPLOYMENTS"]`, false},
		{"release not planned", fmt.Sprintf(forceStatusPreviewBody, true, "[]"), `[]`, false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			result := `{"deployment_id": "33333333-3333-3333-3333-333333333333", "previous_status": "DEPLOYING", "status_written": "FAILED", "replayed_steps": ` + testCase.replayedSteps + `}`
			_, api := newForceStatusTestServer(t, http.StatusOK, testCase.previewBody, http.StatusOK, result)
			var out bytes.Buffer

			if err := forceClusterStatus(context.Background(), api, mustForceStatusInput(t, "FAILED", "stuck"), &out, func() bool { return true }); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), warning) != testCase.warned {
				t.Fatalf("warning shown=%t, expected %t:\n%s", !testCase.warned, testCase.warned, out.String())
			}
			if !strings.Contains(out.String(), "Next step: qovery admin cluster deploy -f ClusterId="+forceStatusClusterID) {
				t.Fatalf("missing the next step:\n%s", out.String())
			}
		})
	}
}

func TestForceClusterStatusNextStepNeverDeploysAStopOrADelete(t *testing.T) {
	deployCommand := "qovery admin cluster deploy"
	cases := []struct {
		statusWritten string
		nextStep      string
	}{
		{"RUNNING", "Next step: qovery admin cluster deploy -f ClusterId=" + forceStatusClusterID + " -f CurrentStatus=DEPLOYED --disable-dry-run\n"},
		{"FAILED", "Next step: qovery admin cluster deploy -f ClusterId=" + forceStatusClusterID + " -f CurrentStatus=DEPLOYMENT_ERROR --disable-dry-run\n"},
		{"STOP_ERROR", "Next step: stop the cluster again, from the Console. Don't deploy it: its last run was a stop.\n"},
		{"DELETE_ERROR", "Next step: delete the cluster again, from the Console. Don't deploy it: its last run was a delete.\n"},
		{"CANCELED", "Next step: check the cluster in the Console before any deploy: q-core wrote the status CANCELED.\n"},
	}
	previewWithRelease := strings.Replace(fmt.Sprintf(forceStatusPreviewBody, true, "[]"), `"replay_steps": []`, `"replay_steps": ["RELEASE_QUEUED_DEPLOYMENTS"]`, 1)
	for _, testCase := range cases {
		t.Run(testCase.statusWritten, func(t *testing.T) {
			result := `{"deployment_id": "33333333-3333-3333-3333-333333333333", "previous_status": "STOPPING", "status_written": "` + testCase.statusWritten + `", "replayed_steps": []}`
			_, api := newForceStatusTestServer(t, http.StatusOK, previewWithRelease, http.StatusOK, result)
			var out bytes.Buffer

			if err := forceClusterStatus(context.Background(), api, mustForceStatusInput(t, "FAILED", "stuck"), &out, func() bool { return true }); err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(out.String(), testCase.nextStep) {
				t.Fatalf("expected the next step %q, got:\n%s", testCase.nextStep, out.String())
			}
			afterConfirmation := out.String()[strings.Index(out.String(), "Status written:"):]
			deploys := strings.HasPrefix(testCase.nextStep, "Next step: "+deployCommand)
			if strings.Contains(afterConfirmation, "Deploying the cluster") != deploys || strings.Contains(afterConfirmation, deployCommand) != deploys {
				t.Fatalf("the output after the force must point at a deploy only for RUNNING and FAILED:\n%s", afterConfirmation)
			}
		})
	}
}

func TestForceClusterStatusStripsHiddenCharactersFromNames(t *testing.T) {
	preview := strings.NewReplacer(`"production"`, `"prod\u001b[2Juc\u202etion\u200b"`, `"acme"`, `"ac\u0007me\u009b\u2066\ufeff"`).Replace(fmt.Sprintf(forceStatusPreviewBody, true, `[{"code": "RECENT_ACTIVITY", "message": "still\u001b[31m run\u2060ning\u2069"}]`))
	_, api := newForceStatusTestServer(t, http.StatusOK, preview, http.StatusOK, "{}")
	var out bytes.Buffer

	_ = forceClusterStatus(context.Background(), api, mustForceStatusInput(t, "FAILED", "stuck"), &out, func() bool { return true })
	output := out.String()
	if strings.ContainsAny(output, "\x1b\x07\u009b\u202e\u200b\u2066\ufeff\u2060\u2069") {
		t.Fatalf("control characters reached the terminal: %q", output)
	}
	for _, expected := range []string{"Cluster:             prod[2Juction (", "Organization:        acme (", "- RECENT_ACTIVITY: still[31m running\n"} {
		if !strings.Contains(output, expected) {
			t.Fatalf("missing %q in output:\n%s", expected, output)
		}
	}
}

type forceStatusTransport struct {
	previewStatus int
	previewBody   string
	postBody      string
	methods       []string
}

func (transport *forceStatusTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.methods = append(transport.methods, request.Method)
	status, body := transport.previewStatus, transport.previewBody
	if request.Method == http.MethodPost {
		status, body = http.StatusOK, transport.postBody
	}
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    request,
	}, nil
}

func runForceStatus(t *testing.T, transport *forceStatusTransport) (confirmed bool, err error) {
	t.Helper()
	api := forceClusterStatusAPI{adminURL: "http://admin.invalid", authorization: "Bearer secret-token", httpClient: &http.Client{Transport: transport}}
	err = forceClusterStatus(context.Background(), api, mustForceStatusInput(t, "FAILED", "stuck"), io.Discard, func() bool {
		confirmed = true
		return true
	})
	return confirmed, err
}

func TestForceClusterStatusStopsOnAMalformedPreview(t *testing.T) {
	cases := []struct {
		body  string
		error string
	}{
		{`<html>`, "invalid character '<' looking for beginning of value"},
		{`{"cluster_name": "prod`, "unexpected end of JSON input"},
		{`[]`, "json: cannot unmarshal array into Go value of type cmd.forceClusterStatusPreview"},
		{`"text"`, "json: cannot unmarshal string into Go value of type cmd.forceClusterStatusPreview"},
		{`42`, "json: cannot unmarshal number into Go value of type cmd.forceClusterStatusPreview"},
		{`true`, "json: cannot unmarshal bool into Go value of type cmd.forceClusterStatusPreview"},
		{`{"refusals": "none"}`, "json: cannot unmarshal string into Go struct field forceClusterStatusPreview.refusals of type []cmd.forceClusterStatusRefusal"},
		{`{"refusals": {}}`, "json: cannot unmarshal object into Go struct field forceClusterStatusPreview.refusals of type []cmd.forceClusterStatusRefusal"},
		{`{"refusals": [null, "x"]}`, "json: cannot unmarshal string into forceClusterStatusPreview.refusals.1 of type cmd.forceClusterStatusRefusal"},
		{`{"refusals": [{"code": 1}]}`, "json: cannot unmarshal number into Go struct field forceClusterStatusPreview.refusals.0.code of type string"},
		{`{"refusals": [{"message": []}]}`, "json: cannot unmarshal array into Go struct field forceClusterStatusPreview.refusals.0.message of type string"},
		{`{"is_cluster_deployed": "false"}`, "json: cannot unmarshal string into Go struct field forceClusterStatusPreview.is_cluster_deployed of type bool"},
		{`{"is_dry_run": 0}`, "json: cannot unmarshal number into Go struct field forceClusterStatusPreview.is_dry_run of type bool"},
		{`{"dispatched": {}}`, "json: cannot unmarshal object into Go struct field forceClusterStatusPreview.dispatched of type bool"},
		{`{"cluster_id": false}`, "json: cannot unmarshal bool into Go struct field forceClusterStatusPreview.cluster_id of type string"},
		{`{"operation": 1}`, "json: cannot unmarshal number into Go struct field forceClusterStatusPreview.operation of type string"},
		{`{"would_write": []}`, "json: cannot unmarshal array into Go struct field forceClusterStatusPreview.would_write of type string"},
		{`{"replay_steps": "x"}`, "json: cannot unmarshal string into Go struct field forceClusterStatusPreview.replay_steps of type []string"},
		{`{"replay_steps": ["x", 2]}`, "json: cannot unmarshal number into forceClusterStatusPreview.replay_steps.1 of type string"},
		{`{"Refusals": "none"}`, "json: cannot unmarshal string into Go struct field forceClusterStatusPreview.Refusals of type []cmd.forceClusterStatusRefusal"},
		{`{"refusals": "none", "refusals": []}`, "json: cannot unmarshal string into Go struct field forceClusterStatusPreview.refusals of type []cmd.forceClusterStatusRefusal"},
		{`{"dispatched": 1, "cluster_id": 2}`, "json: cannot unmarshal number into Go struct field forceClusterStatusPreview.dispatched of type bool"},
	}
	for _, testCase := range cases {
		t.Run(testCase.body, func(t *testing.T) {
			transport := &forceStatusTransport{previewStatus: http.StatusOK, previewBody: testCase.body, postBody: "{}"}
			confirmed, err := runForceStatus(t, transport)
			if err == nil || err.Error() != testCase.error {
				t.Errorf("expected %q, got %v", testCase.error, err)
			}
			if confirmed || len(transport.methods) != 1 {
				t.Errorf("a malformed preview must stop the command: confirmed=%t, requests=%v", confirmed, transport.methods)
			}
		})
	}
}

func TestForceClusterStatusFailsOnAMalformedResult(t *testing.T) {
	cases := []struct {
		body  string
		error string
	}{
		{`[]`, "json: cannot unmarshal array into Go value of type cmd.forceClusterStatusResult"},
		{`{"cluster_id": 1}`, "json: cannot unmarshal number into Go struct field forceClusterStatusResult.cluster_id of type string"},
		{`{"organization_id": 1}`, "json: cannot unmarshal number into Go struct field forceClusterStatusResult.organization_id of type string"},
		{`{"status_written": true}`, "json: cannot unmarshal bool into Go struct field forceClusterStatusResult.status_written of type string"},
		{`{"replayed_steps": [1]}`, "json: cannot unmarshal number into forceClusterStatusResult.replayed_steps.0 of type string"},
	}
	for _, testCase := range cases {
		t.Run(testCase.body, func(t *testing.T) {
			transport := &forceStatusTransport{previewStatus: http.StatusOK, previewBody: fmt.Sprintf(forceStatusPreviewBody, true, "[]"), postBody: testCase.body}
			if _, err := runForceStatus(t, transport); err == nil || err.Error() != testCase.error {
				t.Fatalf("expected %q, got %v", testCase.error, err)
			}
		})
	}
}

func TestForceClusterStatusReadsAtMostOneMiB(t *testing.T) {
	const limit = 1 << 20
	preview := fmt.Sprintf(forceStatusPreviewBody, true, "[]")
	result := `{"status_written": "FAILED"}`
	padded := func(body string, size int) string { return strings.Repeat(" ", size-len(body)) + body }
	cases := []struct {
		name          string
		previewStatus int
		previewBody   string
		postBody      string
		confirmed     bool
		error         string
	}{
		{"preview of 1 MiB", http.StatusOK, padded(preview, limit), result, true, ""},
		{"preview past 1 MiB", http.StatusOK, padded(preview, limit+1), result, false, "unexpected end of JSON input"},
		{"result of 1 MiB", http.StatusOK, preview, padded(result, limit), true, ""},
		{"result past 1 MiB", http.StatusOK, preview, padded(result, limit+1), true, "unexpected end of JSON input"},
		{"error of 1 MiB", http.StatusForbidden, padded("denied", limit), result, false, "force-status preview API returned 403 Forbidden: denied"},
		{"error past 1 MiB", http.StatusForbidden, padded("denied", limit+1), result, false, "force-status preview API returned 403 Forbidden: denie"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			transport := &forceStatusTransport{previewStatus: testCase.previewStatus, previewBody: testCase.previewBody, postBody: testCase.postBody}
			confirmed, err := runForceStatus(t, transport)
			message := ""
			if err != nil {
				message = err.Error()
			}
			if confirmed != testCase.confirmed || message != testCase.error {
				t.Fatalf("expected confirmed=%t and error %q, got confirmed=%t and %q", testCase.confirmed, testCase.error, confirmed, message)
			}
		})
	}
}

func TestIsHiddenFormatCharacter(t *testing.T) {
	for _, r := range []rune{0x200B, 0x200F, 0x202A, 0x202E, 0x2060, 0x2064, 0x2066, 0x2069, 0xFEFF} {
		if !isHiddenFormatCharacter(r) {
			t.Errorf("U+%04X must be stripped", r)
		}
	}
	for _, r := range []rune{'a', 'é', 0x200A, 0x2010, 0x2065, 0x206A, 0x1F680} {
		if isHiddenFormatCharacter(r) {
			t.Errorf("U+%04X must be kept", r)
		}
	}
}
