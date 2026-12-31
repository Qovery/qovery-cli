package pkg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/qovery/qovery-client-go"

	"github.com/qovery/qovery-cli/utils"
)

const (
	// bound of each status and history read, shortened to the budget left
	clusterReadTimeout = 30 * time.Second
	// defaults of `admin cluster deploy --timeout` and `--max-duration`
	defaultClusterDeployDryRunTimeout = 45 * time.Minute
	defaultClusterDeployTimeout       = 90 * time.Minute
	defaultClusterDeployMaxDuration   = 70 * time.Minute
)

// ClusterDeployDeadlines returns the timeout of each cluster and the budget of the whole run (0 = none) in effect.
// A flag not set takes its default for the mode: the budget is on only for an unattended dry run.
func ClusterDeployDeadlines(timeout time.Duration, timeoutSet bool, maxDuration time.Duration, maxDurationSet bool, dryRunDisabled bool, upgrade bool, noConfirm bool) (time.Duration, time.Duration, error) {
	switch {
	case !timeoutSet && dryRunDisabled:
		timeout = defaultClusterDeployTimeout
	case !timeoutSet:
		timeout = defaultClusterDeployDryRunTimeout
	case timeout <= 0:
		return 0, 0, fmt.Errorf("--timeout must be positive, got %s", timeout)
	}
	switch {
	case !maxDurationSet && noConfirm && !dryRunDisabled && !upgrade:
		maxDuration = defaultClusterDeployMaxDuration
	case !maxDurationSet:
		maxDuration = 0
	case maxDuration < 0:
		return 0, 0, fmt.Errorf("--max-duration must not be negative, got %s", maxDuration)
	}
	return timeout, maxDuration, nil
}

// clusterDeploymentRow is one row of a cluster's deployment history. It is read leniently: an unknown enum value or
// a missing field is kept as an empty value, never a failed read.
type clusterDeploymentRow struct {
	deploymentID  string
	status        string
	actionStatus  string
	triggerAction string
	isDryRun      bool
	// createdAt is zero when absent or not RFC 3339
	createdAt   time.Time
	triggeredBy *string
}

type clusterDeploymentHistory struct {
	rows []clusterDeploymentRow
	// serverTime is the Date header of the response, zero when absent
	serverTime time.Time
}

// clusterHistoryGoneError is a 403 or a 404 on the history read: the followed deployment can't be read anymore
type clusterHistoryGoneError struct {
	status string
}

func (e *clusterHistoryGoneError) Error() string {
	return "unexpected status " + e.status
}

// readClusterDeploymentHistory reads the newest rows of the cluster's deployment history, with one sign-in and retry
// on a 401. A failure to get a new access token is returned as a *clusterTokenError.
func readClusterDeploymentHistory(qoveryClient **qovery.APIClient, cluster ClusterDetails, timeout time.Duration) (*clusterDeploymentHistory, error) {
	var tokenErr error
	var body []byte
	_, response, err := RetryQoveryClientApiRequestOnUnauthorized(func(needToRefetchClient bool) (*struct{}, *http.Response, error) {
		if needToRefetchClient {
			client, errQoveryClient := getQoveryClient()
			if errQoveryClient != nil {
				tokenErr = errQoveryClient
				return nil, nil, errQoveryClient
			}
			*qoveryClient = client
		}
		var res *http.Response
		var errRequest error
		res, body, errRequest = getClusterDeploymentHistory((*qoveryClient).GetConfig().DefaultHeader["Authorization"], cluster, timeout)
		return nil, res, errRequest
	})
	switch {
	case tokenErr != nil:
		return nil, &clusterTokenError{err: tokenErr}
	case err != nil:
		return nil, err
	case response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusNotFound:
		return nil, &clusterHistoryGoneError{status: response.Status}
	case response.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("unexpected status %s", response.Status)
	}
	rows, err := decodeClusterDeploymentHistory(body)
	if err != nil {
		return nil, err
	}
	serverTime, _ := http.ParseTime(response.Header.Get("Date"))
	return &clusterDeploymentHistory{rows: rows, serverTime: serverTime}, nil
}

func getClusterDeploymentHistory(authorization string, cluster ClusterDetails, timeout time.Duration) (*http.Response, []byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	url := fmt.Sprintf("%s/organization/%s/cluster/%s/deploymentHistoryV2?pageSize=10", utils.GetAPIBaseURL(), cluster.OrganizationId, cluster.ClusterId)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", authorization)
	req.Header.Set("User-Agent", "CLI "+utils.Version)
	req.Header.Set("Accept", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(res.Body)
	return res, body, nil
}

func decodeClusterDeploymentHistory(body []byte) ([]clusterDeploymentRow, error) {
	var page map[string]any
	if json.Unmarshal(body, &page) != nil {
		return nil, errors.New("the deployment history is not a JSON object")
	}
	results, _ := page["results"].([]any)
	rows := make([]clusterDeploymentRow, 0, len(results))
	for _, result := range results {
		entry, _ := result.(map[string]any)
		identifier, _ := entry["identifier"].(map[string]any)
		auditingData, _ := entry["auditing_data"].(map[string]any)
		row := clusterDeploymentRow{
			deploymentID:  jsonString(identifier, "deployment_id"),
			status:        jsonString(entry, "status"),
			actionStatus:  jsonString(entry, "action_status"),
			triggerAction: jsonString(entry, "trigger_action"),
		}
		row.isDryRun, _ = entry["is_dry_run"].(bool)
		if createdAt, err := time.Parse(time.RFC3339Nano, jsonString(auditingData, "created_at")); err == nil {
			row.createdAt = createdAt
		}
		if triggeredBy, ok := auditingData["triggered_by"].(string); ok {
			row.triggeredBy = &triggeredBy
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func jsonString(object map[string]any, key string) string {
	value, _ := object[key].(string)
	return value
}

// clusterDeploymentEnd maps a row's action_status to the status the cluster ends with; final is false while the
// deployment still runs, unknown values included
func clusterDeploymentEnd(actionStatus string) (status string, final bool) {
	switch actionStatus {
	case "SUCCESS":
		return "DEPLOYED", true
	case "ERROR":
		return "DEPLOYMENT_ERROR", true
	case "CANCELED":
		return "CANCELED", true
	case "NEVER":
		return "RESULT_UNAVAILABLE", true
	}
	return "", false
}

// newestClusterDeployment returns the row created last (the first one on a tie), nil for an empty history
func newestClusterDeployment(rows []clusterDeploymentRow) *clusterDeploymentRow {
	var newest *clusterDeploymentRow
	for i := range rows {
		if newest == nil || rows[i].createdAt.After(newest.createdAt) {
			newest = &rows[i]
		}
	}
	return newest
}

func findClusterDeployment(rows []clusterDeploymentRow, deploymentID string) *clusterDeploymentRow {
	for i := range rows {
		if rows[i].deploymentID == deploymentID {
			return &rows[i]
		}
	}
	return nil
}

// clusterBaseline is the cluster's history as read just before the start
type clusterBaseline struct {
	// newest row, nil for an empty history
	newest *clusterDeploymentRow
	// serverTime is the Date header of that read, zero when absent
	serverTime time.Time
}

// isOwnNewClusterDeployment tells whether a row is the deployment a start with no deployment id created: a new
// DEPLOY row of the mode, triggered by this run's user when known (ownTriggeredBy empty while unknown)
func isOwnNewClusterDeployment(row clusterDeploymentRow, baseline clusterBaseline, postedAt time.Time, dryRun bool, ownTriggeredBy string) bool {
	if row.deploymentID == "" || baseline.newest != nil && row.deploymentID == baseline.newest.deploymentID {
		return false
	}
	if row.createdAt.IsZero() {
		return false
	}
	if !baseline.serverTime.IsZero() {
		if row.createdAt.Before(baseline.serverTime) {
			return false
		}
	} else {
		if baseline.newest != nil && !row.createdAt.After(baseline.newest.createdAt) {
			return false
		}
		if row.createdAt.Before(postedAt.Add(-time.Minute)) {
			return false
		}
	}
	if row.triggerAction != "DEPLOY" || row.isDryRun != dryRun {
		return false
	}
	return ownTriggeredBy == "" || row.triggeredBy == nil || *row.triggeredBy == ownTriggeredBy
}

// findOwnNewClusterDeployment returns the oldest row isOwnNewClusterDeployment accepts, nil when none does
func findOwnNewClusterDeployment(rows []clusterDeploymentRow, baseline clusterBaseline, postedAt time.Time, dryRun bool, ownTriggeredBy string) *clusterDeploymentRow {
	var oldest *clusterDeploymentRow
	for i := range rows {
		if !isOwnNewClusterDeployment(rows[i], baseline, postedAt, dryRun, ownTriggeredBy) {
			continue
		}
		if oldest == nil || rows[i].createdAt.Before(oldest.createdAt) {
			oldest = &rows[i]
		}
	}
	return oldest
}
