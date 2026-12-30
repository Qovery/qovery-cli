package pkg

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qovery/qovery-client-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	oldRowTime = "2026-01-01T00:00:00Z"
	// newRowTime is after the Date header of any test server: a row created after the read before the start
	newRowTime = "2099-01-01T00:00:00Z"
)

func historyJSON(rows ...string) string {
	return `{"page":1,"page_size":10,"results":[` + strings.Join(rows, ",") + `]}`
}

// rowJSON is a real deployment (not a dry run) triggered by user-1
func rowJSON(deploymentID string, actionStatus string, createdAt string) string {
	return customRowJSON(deploymentID, actionStatus, createdAt, "DEPLOY", false, `"user-1"`)
}

func upgradeRowJSON(deploymentID string, createdAt string) string {
	return customRowJSON(deploymentID, "SUCCESS", createdAt, "DEPLOY", false, "null")
}

func customRowJSON(deploymentID string, actionStatus string, createdAt string, triggerAction string, isDryRun bool, triggeredBy string) string {
	return fmt.Sprintf(`{"identifier":{"deployment_id":%q,"cluster_id":"c"},"auditing_data":{"created_at":%q,"updated_at":%q,"triggered_by":%s},`+
		`"status":"DEPLOYED","action_status":%q,"trigger_action":%q,"operation":"","is_dry_run":%t,"reason":""}`,
		deploymentID, createdAt, createdAt, triggeredBy, actionStatus, triggerAction, isDryRun)
}

type fakeClock struct {
	now time.Time
}

func (clock *fakeClock) Now() time.Time {
	return clock.now
}

func (clock *fakeClock) Sleep(d time.Duration) {
	clock.now = clock.now.Add(d)
}

// noAnswer as a deployment id closes the connection of the deploy request: a start with no answer
const noAnswer = "<no answer>"

// followAPI serves the cluster statuses (always DEPLOYED), the deploy requests (answered with the cluster's
// deploymentIDs entry, or no id when absent) and each cluster's history reads, which answer the bodies of histories
// in turn (the last one repeats; a body of 3 digits answers that status), with serverTime as their Date header when
// set. A status read answers after statusDelay, unless the client gave up first; with stallStatusBody, it sends the
// headers and the start of the body at once, and the rest after the delay. It records each request.
type followAPI struct {
	mu              sync.Mutex
	histories       map[string][]string
	deploymentIDs   map[string]string
	serverTime      time.Time
	statusDelay     time.Duration
	stallStatusBody bool
	historyReads    map[string]int
	requests        []string
}

func (api *followAPI) handler(w http.ResponseWriter, r *http.Request) {
	api.mu.Lock()
	defer api.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	api.requests = append(api.requests, r.Method+" "+r.URL.Path)
	var clusterID string
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/organization":
		_, _ = w.Write([]byte(organizationListJSON))
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/status"):
		delay, stall := api.statusDelay, api.stallStatusBody
		api.mu.Unlock()
		body := []byte(deployedClusterStatusJSON)
		if stall {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			_, _ = w.Write(body[:10])
			w.(http.Flusher).Flush()
			body = body[10:]
		}
		select {
		case <-r.Context().Done():
		case <-time.After(delay):
		}
		api.mu.Lock()
		_, _ = w.Write(body)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/deploymentHistoryV2"):
		clusterID = strings.Split(r.URL.Path, "/")[4]
		bodies := api.histories[clusterID]
		body := bodies[min(api.historyReads[clusterID], len(bodies)-1)]
		api.historyReads[clusterID]++
		if !api.serverTime.IsZero() {
			w.Header().Set("Date", api.serverTime.UTC().Format(http.TimeFormat))
		}
		if status, err := strconv.Atoi(body); err == nil && len(body) == 3 {
			w.WriteHeader(status)
			return
		}
		_, _ = w.Write([]byte(body))
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/cluster/deploy/"):
		clusterID = strings.TrimPrefix(r.URL.Path, "/cluster/deploy/")
		id, ok := api.deploymentIDs[clusterID]
		switch {
		case id == noAnswer:
			conn, _, _ := w.(http.Hijacker).Hijack()
			_ = conn.Close()
		case ok:
			_, _ = fmt.Fprintf(w, `{"id":%q,"cluster_id":%q}`, id, clusterID)
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (api *followAPI) requestsOf(clusterID string) []string {
	api.mu.Lock()
	defer api.mu.Unlock()
	var requests []string
	for _, request := range api.requests {
		if strings.Contains(request, "/"+clusterID+"/") || strings.HasSuffix(request, "/"+clusterID) {
			requests = append(requests, request)
		}
	}
	return requests
}

func setupFollow(t *testing.T, histories map[string][]string, deploymentIDs map[string]string) *followAPI {
	t.Helper()
	api := &followAPI{histories: histories, deploymentIDs: deploymentIDs, historyReads: map[string]int{}}
	setupAuth(t, api.handler)
	t.Setenv("ADMIN_URL", os.Getenv("QOVERY_API_URL"))
	storeAccessToken(t, "token")
	return api
}

func followService(t *testing.T, dryRunDisabled bool, parallelRun int, executionMode string, timeout time.Duration, maxDuration time.Duration) *AdminClusterBatchDeployServiceImpl {
	t.Helper()
	service, err := NewAdminClusterBatchDeployServiceImpl(dryRunDisabled, parallelRun, 300, executionMode, "", true, timeout, maxDuration)
	require.NoError(t, err)
	clock := &fakeClock{now: time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)}
	service.now = clock.Now
	service.sleep = clock.Sleep
	return service
}

func followedClusters(ids ...string) []ClusterDetails {
	var clusters []ClusterDetails
	for _, id := range ids {
		clusters = append(clusters, ClusterDetails{OrganizationId: "org-1", ClusterId: id, ClusterName: id})
	}
	return clusters
}

func statusesOf(clusters []ClusterDetails) []string {
	var statuses []string
	for _, cluster := range clusters {
		statuses = append(statuses, cluster.ClusterId+"="+cluster.CurrentStatus)
	}
	return statuses
}

var baselineHistory = historyJSON(rowJSON("d-old", "SUCCESS", oldRowTime))

func TestClusterDeployDeadlines(t *testing.T) {
	for _, tc := range []struct {
		name                                 string
		timeout                              time.Duration
		timeoutSet                           bool
		maxDuration                          time.Duration
		maxDurationSet                       bool
		dryRunDisabled, upgrade, noConfirm   bool
		expectedTimeout, expectedMaxDuration time.Duration
	}{
		{name: "attended dry run", expectedTimeout: 45 * time.Minute},
		{name: "unattended dry run", noConfirm: true, expectedTimeout: 45 * time.Minute, expectedMaxDuration: 70 * time.Minute},
		{name: "unattended deployment", dryRunDisabled: true, noConfirm: true, expectedTimeout: 90 * time.Minute},
		{name: "unattended upgrade", dryRunDisabled: true, upgrade: true, noConfirm: true, expectedTimeout: 90 * time.Minute},
		{name: "unattended upgrade dry run", upgrade: true, noConfirm: true, expectedTimeout: 45 * time.Minute},
		{name: "values set", timeout: time.Minute, timeoutSet: true, maxDuration: time.Hour, maxDurationSet: true, dryRunDisabled: true, expectedTimeout: time.Minute, expectedMaxDuration: time.Hour},
		{name: "budget turned off", maxDuration: 0, maxDurationSet: true, noConfirm: true, expectedTimeout: 45 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			timeout, maxDuration, err := ClusterDeployDeadlines(tc.timeout, tc.timeoutSet, tc.maxDuration, tc.maxDurationSet, tc.dryRunDisabled, tc.upgrade, tc.noConfirm)
			require.NoError(t, err)
			assert.Equal(t, tc.expectedTimeout, timeout)
			assert.Equal(t, tc.expectedMaxDuration, maxDuration)
		})
	}

	_, _, err := ClusterDeployDeadlines(0, true, 0, false, false, false, false)
	assert.EqualError(t, err, "--timeout must be positive, got 0s")
	_, _, err = ClusterDeployDeadlines(0, false, -5*time.Minute, true, false, false, false)
	assert.EqualError(t, err, "--max-duration must not be negative, got -5m0s")
}

func TestClusterDeploymentEnd(t *testing.T) {
	for actionStatus, expected := range map[string]string{
		"SUCCESS":  "DEPLOYED",
		"ERROR":    "DEPLOYMENT_ERROR",
		"CANCELED": "CANCELED",
		"NEVER":    "RESULT_UNAVAILABLE",
	} {
		status, final := clusterDeploymentEnd(actionStatus)
		assert.True(t, final, actionStatus)
		assert.Equal(t, expected, status, actionStatus)
	}
	for _, actionStatus := range []string{"QUEUED", "ONGOING", "EXECUTING", "CANCELING", "SOMETHING_NEW", ""} {
		_, final := clusterDeploymentEnd(actionStatus)
		assert.False(t, final, actionStatus)
	}
}

func TestDecodeClusterDeploymentHistoryIsLenient(t *testing.T) {
	rows, err := decodeClusterDeploymentHistory([]byte(historyJSON(
		customRowJSON("d-1", "SOMETHING_NEW", "2026-12-30T10:00:00.123456Z", "SOMETHING_ELSE", true, "null"),
		`{"identifier":{"deployment_id":"d-2"},"auditing_data":{"triggered_by":{"name":"x"}},"is_dry_run":"yes"}`,
	)))
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, clusterDeploymentRow{
		deploymentID: "d-1", status: "DEPLOYED", actionStatus: "SOMETHING_NEW", triggerAction: "SOMETHING_ELSE", isDryRun: true,
		createdAt: time.Date(2026, 12, 30, 10, 0, 0, 123456000, time.UTC),
	}, rows[0])
	assert.Equal(t, clusterDeploymentRow{deploymentID: "d-2"}, rows[1])

	rows, err = decodeClusterDeploymentHistory([]byte("null"))
	require.NoError(t, err)
	assert.Empty(t, rows)
	for _, body := range []string{"", "[1]", "x"} {
		_, err = decodeClusterDeploymentHistory([]byte(body))
		assert.EqualError(t, err, "the deployment history is not a JSON object", body)
	}
}

func TestNewestClusterDeploymentIsTheLastCreated(t *testing.T) {
	rows := []clusterDeploymentRow{
		{deploymentID: "d-1", createdAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
		{deploymentID: "d-2", createdAt: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)},
		{deploymentID: "d-3", createdAt: time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)},
	}
	assert.Equal(t, "d-2", newestClusterDeployment(rows).deploymentID)
	assert.Nil(t, newestClusterDeployment(nil))
}

func TestIsOwnNewClusterDeployment(t *testing.T) {
	at := func(minute int) time.Time { return time.Date(2026, 12, 30, 12, minute, 0, 0, time.UTC) }
	user := "user-1"
	other := "user-2"
	baselineRow := clusterDeploymentRow{deploymentID: "d-old", actionStatus: "SUCCESS", triggerAction: "DEPLOY", createdAt: at(0)}
	baseline := clusterBaseline{newest: &baselineRow, serverTime: at(10)}
	own := clusterDeploymentRow{deploymentID: "d-new", actionStatus: "ONGOING", triggerAction: "DEPLOY", isDryRun: true, createdAt: at(10), triggeredBy: &user}
	postedAt := at(10)

	assert.True(t, isOwnNewClusterDeployment(own, baseline, postedAt, true, "user-1"))
	assert.True(t, isOwnNewClusterDeployment(own, baseline, postedAt, true, ""), "triggered_by not learnt yet")
	withoutUser := own
	withoutUser.triggeredBy = nil
	assert.True(t, isOwnNewClusterDeployment(withoutUser, baseline, postedAt, true, "user-1"), "row with no triggered_by")
	assert.True(t, isOwnNewClusterDeployment(own, clusterBaseline{serverTime: at(10)}, postedAt, true, "user-1"), "empty history before the start")

	for name, row := range map[string]clusterDeploymentRow{
		"the baseline":                {deploymentID: "d-old", actionStatus: "ONGOING", triggerAction: "DEPLOY", isDryRun: true, createdAt: at(11), triggeredBy: &user},
		"no deployment id":            {actionStatus: "ONGOING", triggerAction: "DEPLOY", isDryRun: true, createdAt: at(10), triggeredBy: &user},
		"created before the baseline": {deploymentID: "d-new", actionStatus: "ONGOING", triggerAction: "DEPLOY", isDryRun: true, createdAt: at(9), triggeredBy: &user},
		"no created_at":               {deploymentID: "d-new", actionStatus: "ONGOING", triggerAction: "DEPLOY", isDryRun: true, triggeredBy: &user},
		"a delete":                    {deploymentID: "d-new", actionStatus: "ONGOING", triggerAction: "DELETE", isDryRun: true, createdAt: at(10), triggeredBy: &user},
		"a stop":                      {deploymentID: "d-new", actionStatus: "ONGOING", triggerAction: "STOP", isDryRun: true, createdAt: at(10), triggeredBy: &user},
		"the other mode":              {deploymentID: "d-new", actionStatus: "ONGOING", triggerAction: "DEPLOY", isDryRun: false, createdAt: at(10), triggeredBy: &user},
		"someone else":                {deploymentID: "d-new", actionStatus: "ONGOING", triggerAction: "DEPLOY", isDryRun: true, createdAt: at(10), triggeredBy: &other},
	} {
		assert.False(t, isOwnNewClusterDeployment(row, baseline, postedAt, true, "user-1"), name)
	}

	// with no Date header: newer than the baseline row and no earlier than the start less a minute
	noServerTime := clusterBaseline{newest: &baselineRow}
	assert.True(t, isOwnNewClusterDeployment(own, noServerTime, postedAt, true, "user-1"))
	sameAsBaseline := own
	sameAsBaseline.createdAt = at(0)
	assert.False(t, isOwnNewClusterDeployment(sameAsBaseline, noServerTime, at(0), true, "user-1"))
	beforeTheStart := own
	beforeTheStart.createdAt = at(8)
	assert.False(t, isOwnNewClusterDeployment(beforeTheStart, noServerTime, postedAt, true, "user-1"))
	withinAMinute := own
	withinAMinute.createdAt = at(9)
	assert.True(t, isOwnNewClusterDeployment(withinAMinute, noServerTime, postedAt, true, "user-1"))
}

func TestFindOwnNewClusterDeploymentTakesTheOldest(t *testing.T) {
	at := func(minute int) time.Time { return time.Date(2026, 12, 30, 12, minute, 0, 0, time.UTC) }
	rows := []clusterDeploymentRow{
		{deploymentID: "d-3", triggerAction: "DEPLOY", createdAt: at(13)},
		{deploymentID: "d-2", triggerAction: "DEPLOY", createdAt: at(12)},
		{deploymentID: "d-stop", triggerAction: "STOP", createdAt: at(11)},
	}
	baseline := clusterBaseline{serverTime: at(10)}
	assert.Equal(t, "d-2", findOwnNewClusterDeployment(rows, baseline, at(10), false, "").deploymentID)
	assert.Nil(t, findOwnNewClusterDeployment(rows[2:], baseline, at(10), false, ""))
}

func TestDeployEndsByTheRowWhateverTheClusterStatus(t *testing.T) {
	for actionStatus, expected := range map[string]string{"SUCCESS": "DEPLOYED", "ERROR": "DEPLOYMENT_ERROR", "CANCELED": "CANCELED"} {
		t.Run(actionStatus, func(t *testing.T) {
			api := setupFollow(t, map[string][]string{"c-1": {
				baselineHistory,
				historyJSON(rowJSON("d-new", "ONGOING", newRowTime), rowJSON("d-old", "SUCCESS", oldRowTime)),
				historyJSON(rowJSON("d-new", actionStatus, newRowTime), rowJSON("d-old", "SUCCESS", oldRowTime)),
			}}, map[string]string{"c-1": "d-new"})

			result, err := followService(t, true, 1, "batch", time.Hour, 0).Deploy(followedClusters("c-1"))

			require.NoError(t, err)
			assert.Equal(t, []string{"c-1=" + expected}, statusesOf(result.ProcessedClusters))
			assert.Empty(t, result.ClustersWithoutResult)
			assert.Equal(t, []string{
				"GET /organization/org-1/cluster/c-1/status",
				"GET /organization/org-1/cluster/c-1/deploymentHistoryV2",
				"POST /cluster/deploy/c-1",
				"GET /organization/org-1/cluster/c-1/deploymentHistoryV2",
				"GET /organization/org-1/cluster/c-1/deploymentHistoryV2",
			}, api.requestsOf("c-1"), "the cluster status is read before the start only")
		})
	}
}

func TestDeployEndsANeverRunDeploymentWithoutResult(t *testing.T) {
	setupFollow(t, map[string][]string{"c-1": {baselineHistory, historyJSON(rowJSON("d-new", "NEVER", newRowTime))}}, map[string]string{"c-1": "d-new"})

	result, err := followService(t, true, 1, "batch", time.Hour, 0).Deploy(followedClusters("c-1"))

	require.NoError(t, err)
	assert.Empty(t, result.ProcessedClusters)
	assert.Equal(t, []string{"c-1=RESULT_UNAVAILABLE"}, statusesOf(result.ClustersWithoutResult))
}

func TestDeployEndsALostRowWithoutResult(t *testing.T) {
	for name, histories := range map[string][]string{
		"missing twice": {baselineHistory, historyJSON(rowJSON("d-new", "ONGOING", newRowTime)), baselineHistory, "{}", historyJSON(rowJSON("d-new", "SUCCESS", newRowTime))},
		"403":           {baselineHistory, "403"},
		"404":           {baselineHistory, "404"},
	} {
		t.Run(name, func(t *testing.T) {
			setupFollow(t, map[string][]string{"c-1": histories}, map[string]string{"c-1": "d-new"})

			result, err := followService(t, true, 1, "batch", time.Hour, 0).Deploy(followedClusters("c-1"))

			require.NoError(t, err)
			assert.Empty(t, result.ProcessedClusters)
			assert.Equal(t, []string{"c-1=RESULT_UNAVAILABLE"}, statusesOf(result.ClustersWithoutResult))
		})
	}
}

func TestDeployFollowsTheOwnNewRowOfAStartWithNoID(t *testing.T) {
	someoneElses := []string{
		customRowJSON("d-stop", "ONGOING", newRowTime, "STOP", false, `"user-1"`),
		customRowJSON("d-delete", "ONGOING", newRowTime, "DELETE", false, `"user-1"`),
		customRowJSON("d-dry-run", "ONGOING", newRowTime, "DEPLOY", true, `"user-1"`),
		customRowJSON("d-before", "SUCCESS", oldRowTime, "DEPLOY", false, `"user-1"`),
	}
	t.Run("matching row", func(t *testing.T) {
		setupFollow(t, map[string][]string{"c-1": {
			baselineHistory,
			historyJSON(append([]string{rowJSON("d-own", "ONGOING", newRowTime)}, someoneElses...)...),
			historyJSON(append([]string{rowJSON("d-own", "ERROR", newRowTime)}, someoneElses...)...),
		}}, map[string]string{})

		result, err := followService(t, true, 1, "batch", time.Hour, 0).Deploy(followedClusters("c-1"))

		require.NoError(t, err)
		assert.Equal(t, []string{"c-1=DEPLOYMENT_ERROR"}, statusesOf(result.ProcessedClusters))
	})
	t.Run("someone else's rows only", func(t *testing.T) {
		api := setupFollow(t, map[string][]string{"c-1": {baselineHistory, historyJSON(someoneElses...)}}, map[string]string{})

		result, err := followService(t, true, 1, "batch", time.Hour, 0).Deploy(followedClusters("c-1"))

		require.NoError(t, err)
		assert.Empty(t, result.ProcessedClusters)
		assert.Equal(t, []string{"c-1=RESULT_UNAVAILABLE"}, statusesOf(result.ClustersWithoutResult))
		assert.Equal(t, 3, api.historyReads["c-1"], "the read before the start, then two reads with no matching row")
	})
}

func TestDeployFollowsTheOwnNewRowOfAStartWithNoAnswer(t *testing.T) {
	setupFollow(t, map[string][]string{"c-1": {
		baselineHistory,
		historyJSON(rowJSON("d-own", "ONGOING", newRowTime), rowJSON("d-old", "SUCCESS", oldRowTime)),
		historyJSON(rowJSON("d-own", "SUCCESS", newRowTime), rowJSON("d-old", "SUCCESS", oldRowTime)),
	}}, map[string]string{"c-1": noAnswer})

	result, err := followService(t, true, 1, "batch", time.Hour, 0).Deploy(followedClusters("c-1"))

	require.NoError(t, err)
	assert.Equal(t, []string{"c-1=DEPLOYED"}, statusesOf(result.ProcessedClusters))
	assert.Empty(t, result.ClustersWithoutResult)
}

func TestDeployMatchesARowOfAStartWithNoAnswerByTheDateOfTheReadBeforeTheStart(t *testing.T) {
	// the start is at 2026-12-30T12:00:00Z: with no Date header, a row from a minute before it on would be followed
	for name, tc := range map[string]struct {
		serverTime, rowTime string
		expected            []string
	}{
		"created before the Date, after the start": {"2099-01-02T00:00:00Z", newRowTime, nil},
		"created at the Date, before the start":    {"2026-06-01T00:00:00Z", "2026-06-01T00:00:00Z", []string{"c-1=DEPLOYED"}},
	} {
		t.Run(name, func(t *testing.T) {
			api := setupFollow(t, map[string][]string{"c-1": {
				baselineHistory,
				historyJSON(rowJSON("d-own", "ONGOING", tc.rowTime), rowJSON("d-old", "SUCCESS", oldRowTime)),
				historyJSON(rowJSON("d-own", "SUCCESS", tc.rowTime), rowJSON("d-old", "SUCCESS", oldRowTime)),
			}}, map[string]string{"c-1": noAnswer})
			serverTime, err := time.Parse(time.RFC3339, tc.serverTime)
			require.NoError(t, err)
			api.serverTime = serverTime

			result, err := followService(t, true, 1, "batch", time.Hour, 0).Deploy(followedClusters("c-1"))

			require.NoError(t, err)
			assert.Equal(t, tc.expected, statusesOf(result.ProcessedClusters))
			if tc.expected == nil {
				assert.Equal(t, []string{"c-1=START_UNCONFIRMED"}, statusesOf(result.ClustersWithoutResult))
			}
		})
	}
}

func TestDeployDoesNotCountAFailedReadAsAMissForAStartWithNoID(t *testing.T) {
	setupFollow(t, map[string][]string{"c-1": {
		baselineHistory,
		"500",
		"500",
		historyJSON(rowJSON("d-own", "SUCCESS", newRowTime), rowJSON("d-old", "SUCCESS", oldRowTime)),
	}}, map[string]string{})

	result, err := followService(t, true, 1, "batch", time.Hour, 0).Deploy(followedClusters("c-1"))

	require.NoError(t, err)
	assert.Equal(t, []string{"c-1=DEPLOYED"}, statusesOf(result.ProcessedClusters))
	assert.Empty(t, result.ClustersWithoutResult)
}

func TestDeployBoundsEachHistoryReadBy30sAndByTheBudgetLeft(t *testing.T) {
	setupFollow(t, map[string][]string{"c-1": {baselineHistory, historyJSON(rowJSON("d-1", "ONGOING", newRowTime))}}, map[string]string{"c-1": "d-1"})
	service := followService(t, true, 1, "on-the-fly", time.Hour, 10*time.Minute+10*time.Second)
	var timeouts []time.Duration
	service.readHistory = func(qoveryClient **qovery.APIClient, cluster ClusterDetails, timeout time.Duration) (*clusterDeploymentHistory, error) {
		timeouts = append(timeouts, timeout)
		return readClusterDeploymentHistory(qoveryClient, cluster, timeout)
	}

	result, err := service.Deploy(followedClusters("c-1"))

	require.NoError(t, err)
	assert.Equal(t, []string{"c-1=TIMED_OUT"}, statusesOf(result.ClustersWithoutResult))
	assert.Equal(t, []time.Duration{30 * time.Second, 30 * time.Second, 10 * time.Second}, timeouts,
		"the read before the start and the checks at 5 and 10 minutes, the last one with 10 s of budget left")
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
	return string(out)
}

func TestDeployEndsAHungStatusReadBeforeTheStartAtTheBudget(t *testing.T) {
	cases := []struct {
		name      string
		stallBody bool
		reason    func() string
	}{
		{"no headers", false, func() string {
			return fmt.Sprintf("Get %q: context deadline exceeded", os.Getenv("QOVERY_API_URL")+"/organization/org-1/cluster/c-1/status")
		}},
		// The body read fails, not the request: Go's error is the context's alone.
		{"headers, then a stalled body", true, func() string { return "context deadline exceeded" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			api := setupFollow(t, map[string][]string{"c-1": {baselineHistory}}, map[string]string{"c-1": "d-1"})
			api.statusDelay = 5 * time.Second
			api.stallStatusBody = c.stallBody
			var result *ClusterBatchDeployResult
			var err error
			readStarted := time.Now()

			out := captureStdout(t, func() {
				result, err = followService(t, true, 1, "batch", time.Hour, 200*time.Millisecond).Deploy(followedClusters("c-1"))
			})

			require.NoError(t, err)
			assert.Less(t, time.Since(readStarted), 2*time.Second, "the read stops at the 200ms budget, far before the server's 5s")
			assert.Equal(t, []string{"c-1=NOT_STARTED"}, statusesOf(result.ClustersWithoutResult))
			assert.Equal(t, []string{"GET /organization/org-1/cluster/c-1/status"}, api.requestsOf("c-1"))
			assert.Contains(t, out, "[Organization '' - Cluster 'c-1'] - Not started: cannot read the cluster status: "+c.reason()+"\n")
		})
	}
}

func TestDeployNeverTakesSomeoneElsesRowForAStartWithNoAnswer(t *testing.T) {
	for name, row := range map[string]string{
		"another user":                customRowJSON("d-x", "ONGOING", newRowTime, "DEPLOY", false, `"user-2"`),
		"a delete":                    customRowJSON("d-x", "ONGOING", newRowTime, "DELETE", false, `"user-1"`),
		"a stop":                      customRowJSON("d-x", "ONGOING", newRowTime, "STOP", false, `"user-1"`),
		"the other mode":              customRowJSON("d-x", "ONGOING", newRowTime, "DEPLOY", true, `"user-1"`),
		"created before the baseline": customRowJSON("d-x", "ONGOING", oldRowTime, "DEPLOY", false, `"user-1"`),
		"no deployment id":            customRowJSON("", "ONGOING", newRowTime, "DEPLOY", false, `"user-1"`),
	} {
		t.Run(name, func(t *testing.T) {
			// c-1's start gives an id: its row teaches the run's user, user-1
			setupFollow(t, map[string][]string{
				"c-1": {baselineHistory, historyJSON(rowJSON("d-1", "SUCCESS", newRowTime))},
				"c-2": {baselineHistory, historyJSON(row, rowJSON("d-old", "SUCCESS", oldRowTime))},
			}, map[string]string{"c-1": "d-1", "c-2": noAnswer})

			result, err := followService(t, true, 2, "batch", time.Hour, 0).Deploy(followedClusters("c-1", "c-2"))

			require.NoError(t, err)
			assert.Equal(t, []string{"c-1=DEPLOYED"}, statusesOf(result.ProcessedClusters))
			assert.Equal(t, []string{"c-2=START_UNCONFIRMED"}, statusesOf(result.ClustersWithoutResult))
		})
	}
}

func TestDeployMatchesOnlyRowsOfTheUserLearntFromAStartWithAnID(t *testing.T) {
	setupFollow(t, map[string][]string{
		"c-1": {baselineHistory, historyJSON(rowJSON("d-1", "ONGOING", newRowTime))},
		"c-2": {baselineHistory, historyJSON(customRowJSON("d-2", "ONGOING", newRowTime, "DEPLOY", false, `"user-2"`))},
	}, map[string]string{"c-1": "d-1"})

	result, err := followService(t, true, 2, "on-the-fly", 20*time.Minute, 0).Deploy(followedClusters("c-1", "c-2"))

	require.NoError(t, err)
	assert.Equal(t, []string{"c-2=RESULT_UNAVAILABLE", "c-1=TIMED_OUT"}, statusesOf(result.ClustersWithoutResult))
}

func TestDeploySignsInAgainOnA401OnAHistoryRead(t *testing.T) {
	api := setupFollow(t, map[string][]string{"c-1": {baselineHistory, "401", historyJSON(rowJSON("d-new", "SUCCESS", newRowTime))}}, map[string]string{"c-1": "d-new"})

	result, err := followService(t, true, 1, "batch", time.Hour, 0).Deploy(followedClusters("c-1"))

	require.NoError(t, err)
	assert.Equal(t, []string{"c-1=DEPLOYED"}, statusesOf(result.ProcessedClusters))
	assert.Equal(t, 3, api.historyReads["c-1"], "the 401 read is sent again in the same check")
}

func TestDeployLeavesABusyClusterByHistoryNotTriggered(t *testing.T) {
	api := setupFollow(t, map[string][]string{"c-1": {historyJSON(customRowJSON("d-running", "ONGOING", oldRowTime, "DEPLOY", true, `"user-2"`))}}, map[string]string{"c-1": "d-new"})

	result, err := followService(t, true, 1, "batch", time.Hour, 0).Deploy(followedClusters("c-1"))

	require.NoError(t, err)
	assert.Equal(t, []string{"c-1="}, statusesOf(result.PendingClusters))
	assert.NotContains(t, api.requestsOf("c-1"), "POST /cluster/deploy/c-1")
}

func TestDeployTimedOutClusterKeepsItsSlotUntilItsRowEnds(t *testing.T) {
	ongoing := historyJSON(rowJSON("d-1", "ONGOING", newRowTime))
	api := setupFollow(t, map[string][]string{
		"c-1": {baselineHistory, ongoing, ongoing, ongoing, historyJSON(rowJSON("d-1", "SUCCESS", newRowTime))},
		"c-2": {baselineHistory, historyJSON(rowJSON("d-2", "SUCCESS", newRowTime))},
	}, map[string]string{"c-1": "d-1", "c-2": "d-2"})

	// a check every 5 minutes: c-1 times out at the second one and ends at the fourth
	result, err := followService(t, true, 1, "on-the-fly", 10*time.Minute, 0).Deploy(followedClusters("c-1", "c-2"))

	require.NoError(t, err)
	assert.Equal(t, []string{"c-1=DEPLOYED", "c-2=DEPLOYED"}, statusesOf(result.ProcessedClusters))
	assert.Empty(t, result.ClustersWithoutResult)
	assert.Equal(t, 5, api.historyReads["c-1"])
}

func TestDeployEndsTimedOutClustersWithoutWaitingOnceNothingIsLeftToStart(t *testing.T) {
	api := setupFollow(t, map[string][]string{"c-1": {baselineHistory, historyJSON(rowJSON("d-1", "ONGOING", newRowTime))}}, map[string]string{"c-1": "d-1"})

	result, err := followService(t, true, 1, "batch", 10*time.Minute, 0).Deploy(followedClusters("c-1"))

	require.NoError(t, err)
	assert.Empty(t, result.ProcessedClusters)
	assert.Equal(t, []string{"c-1=TIMED_OUT"}, statusesOf(result.ClustersWithoutResult))
	assert.Equal(t, 3, api.historyReads["c-1"], "the read before the start, then the checks at 5 and 10 minutes")
}

func TestDeployBudgetEndsTheRunningClustersAndLeavesTheOthersNotStarted(t *testing.T) {
	for name, timeout := range map[string]time.Duration{"timed out before": 10 * time.Minute, "within its timeout": time.Hour} {
		t.Run(name, func(t *testing.T) {
			api := setupFollow(t, map[string][]string{
				"c-1": {baselineHistory, historyJSON(rowJSON("d-1", "ONGOING", newRowTime))},
				"c-2": {baselineHistory},
				"c-3": {baselineHistory},
			}, map[string]string{"c-1": "d-1"})

			result, err := followService(t, true, 1, "on-the-fly", timeout, 30*time.Minute).Deploy(followedClusters("c-1", "c-2", "c-3"))

			require.NoError(t, err)
			assert.Empty(t, result.ProcessedClusters)
			assert.Equal(t, []string{"c-1=TIMED_OUT", "c-2=NOT_STARTED", "c-3=NOT_STARTED"}, statusesOf(result.ClustersWithoutResult))
			assert.Equal(t, 6, api.historyReads["c-1"], "the read before the start, then a check every 5 minutes up to the budget")
			assert.Empty(t, api.requestsOf("c-2"))
		})
	}
}

func TestDeploySkipsEveryUpgradeInDryRun(t *testing.T) {
	setupAuth(t, noAPICallExpected(t))
	service, err := NewAdminClusterBatchDeployServiceImpl(false, 1, 0, "batch", "1.36", true, time.Hour, 0)
	require.NoError(t, err)

	result, err := service.Deploy(followedClusters("c-1", "c-2"))

	require.NoError(t, err)
	assert.Empty(t, result.ProcessedClusters)
	assert.Equal(t, []string{"c-1=UPGRADE_SKIPPED", "c-2=UPGRADE_SKIPPED"}, statusesOf(result.ClustersWithoutResult))
}
