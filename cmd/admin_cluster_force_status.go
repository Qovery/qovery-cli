package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/qovery/qovery-cli/utils"
	"github.com/spf13/cobra"
)

const (
	forceClusterStatusReasonMaxLength = 500
	releaseQueuedDeploymentsStep      = "RELEASE_QUEUED_DEPLOYMENTS"
)

var (
	adminClusterForceStatusClusterID string
	adminClusterForceStatusStatus    string
	adminClusterForceStatusReason    string

	forceClusterStatusUUIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

var adminClusterForceStatusCmd = &cobra.Command{
	Use:   "force-status",
	Short: "Force the status of a cluster deployment stuck in a non-final status",
	Long: `Force the status of the latest deployment of a cluster stuck in a non-final status, when the engine never finished it.

The command first shows what q-core would do, and stops if q-core refuses to force the status.
Otherwise it asks for confirmation, writes the status and prints the next step.

Prefer --status FAILED. When the cluster was meant to run, redeploy it next with "qovery admin cluster deploy".
When it was being stopped or deleted, FAILED writes STOP_ERROR or DELETE_ERROR: stop or delete it again, never deploy it.
Force RUNNING only when the engine logs show that the deployment succeeded.

The reason is required: one line, at most 500 characters.
It shows in the customer's audit log: write no ticket link, no other customer's name and no secret.

Example:
qovery admin cluster force-status --cluster-id <cluster-id> --status FAILED --reason "engine pod OOM-killed, deployment never finished"`,
	Args: cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		utils.Capture(cmd)

		input, err := newForceClusterStatusInput(adminClusterForceStatusClusterID, adminClusterForceStatusStatus, adminClusterForceStatusReason)
		if err != nil {
			utils.PrintlnError(err)
			os.Exit(1)
		}
		tokenType, token, err := utils.GetAccessToken(false)
		if err != nil {
			utils.PrintlnError(err)
			os.Exit(1)
		}
		api := forceClusterStatusAPI{
			adminURL:      utils.GetAdminUrl(),
			authorization: utils.GetAuthorizationHeaderValue(tokenType, token),
			httpClient:    &http.Client{Timeout: 60 * time.Second},
		}
		confirm := func() bool { return utils.Validate("force status") }
		if err := forceClusterStatus(context.Background(), api, input, os.Stdout, confirm); err != nil {
			utils.PrintlnError(err)
			os.Exit(1)
		}
	},
}

type forceClusterStatusInput struct {
	clusterID string
	status    string
	reason    string
}

// newForceClusterStatusInput applies q-core's rules locally, so a bad input makes no HTTP call.
func newForceClusterStatusInput(clusterID string, status string, reason string) (forceClusterStatusInput, error) {
	if !forceClusterStatusUUIDPattern.MatchString(clusterID) {
		return forceClusterStatusInput{}, fmt.Errorf("invalid --cluster-id %q: expected a UUID", clusterID)
	}
	if status != "RUNNING" && status != "FAILED" {
		return forceClusterStatusInput{}, fmt.Errorf("invalid --status %q: expected RUNNING or FAILED", status)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return forceClusterStatusInput{}, errors.New("--reason is required: say why the status is forced")
	}
	if length := utf16Length(reason); length > forceClusterStatusReasonMaxLength {
		return forceClusterStatusInput{}, fmt.Errorf("--reason is too long: %d characters, at most %d", length, forceClusterStatusReasonMaxLength)
	}
	if strings.ContainsFunc(reason, isHiddenCharacter) {
		return forceClusterStatusInput{}, errors.New("--reason must be one line, without control or hidden characters")
	}
	return forceClusterStatusInput{clusterID: clusterID, status: status, reason: reason}, nil
}

// utf16Length counts like Kotlin's String.length, which q-core checks the reason with.
func utf16Length(text string) int {
	length := 0
	for _, r := range text {
		length += utf16.RuneLen(r)
	}
	return length
}

type forceClusterStatusRefusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type forceClusterStatusPreview struct {
	ClusterID         string                      `json:"cluster_id"`
	ClusterName       string                      `json:"cluster_name"`
	OrganizationID    string                      `json:"organization_id"`
	OrganizationName  string                      `json:"organization_name"`
	DeploymentID      string                      `json:"deployment_id"`
	CurrentStatus     string                      `json:"current_status"`
	DesiredStatus     string                      `json:"desired_status"`
	IsDryRun          bool                        `json:"is_dry_run"`
	Operation         *string                     `json:"operation"`
	IsClusterDeployed bool                        `json:"is_cluster_deployed"`
	Dispatched        bool                        `json:"dispatched"`
	LastActivityAt    string                      `json:"last_activity_at"`
	AllowedAfter      string                      `json:"allowed_after"`
	WouldWrite        *string                     `json:"would_write"`
	ReplaySteps       []string                    `json:"replay_steps"`
	Refusals          []forceClusterStatusRefusal `json:"refusals"`
}

type forceClusterStatusRequest struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
}

type forceClusterStatusResult struct {
	ClusterID      string   `json:"cluster_id"`
	OrganizationID string   `json:"organization_id"`
	DeploymentID   string   `json:"deployment_id"`
	PreviousStatus string   `json:"previous_status"`
	StatusWritten  string   `json:"status_written"`
	ReplayedSteps  []string `json:"replayed_steps"`
}

type forceClusterStatusAPI struct {
	adminURL      string
	authorization string
	httpClient    *http.Client
}

func (api forceClusterStatusAPI) url(clusterID string) string {
	return strings.TrimRight(api.adminURL, "/") + "/cluster/" + url.PathEscape(clusterID) + "/forceStatus"
}

func (api forceClusterStatusAPI) preview(ctx context.Context, clusterID string, status string) (*forceClusterStatusPreview, error) {
	var preview forceClusterStatusPreview
	err := api.call(ctx, "force-status preview API", http.MethodGet, api.url(clusterID)+"?status="+url.QueryEscape(status), nil, &preview)
	if err != nil {
		return nil, err
	}
	return &preview, nil
}

func (api forceClusterStatusAPI) force(ctx context.Context, clusterID string, request forceClusterStatusRequest) (*forceClusterStatusResult, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	var result forceClusterStatusResult
	if err := api.call(ctx, "force-status API", http.MethodPost, api.url(clusterID), body, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (api forceClusterStatusAPI) call(ctx context.Context, operation string, method string, target string, body []byte, decoded any) error {
	var requestBody io.Reader
	if body != nil {
		requestBody = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, target, requestBody)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", api.authorization)
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}

	response, err := api.httpClient.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()

	responseBody, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return &httpStatusError{
			operation:  operation,
			statusCode: response.StatusCode,
			status:     response.Status,
			body:       problemDetailOrHint(response.StatusCode, responseBody),
		}
	}
	return json.Unmarshal(responseBody, decoded)
}

// problemDetailOrHint is problemDetail, or what to do when a 401 or 403 body says nothing.
func problemDetailOrHint(statusCode int, body []byte) string {
	detail := problemDetail(body)
	if detail != "" {
		return detail
	}
	switch statusCode {
	case http.StatusUnauthorized:
		return `log in again with "qovery auth"`
	case http.StatusForbidden:
		return "this command needs a Qovery admin account"
	default:
		return detail
	}
}

// problemDetail returns the `detail` of an RFC 9457 problem body, else the whole body.
func problemDetail(body []byte) string {
	var problem struct {
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(body, &problem); err == nil && problem.Detail != "" {
		return problem.Detail
	}
	return strings.TrimSpace(string(body))
}

func forceClusterStatus(
	ctx context.Context,
	api forceClusterStatusAPI,
	input forceClusterStatusInput,
	out io.Writer,
	confirm func() bool,
) error {
	preview, err := api.preview(ctx, input.clusterID, input.status)
	if err != nil {
		return err
	}
	printForceClusterStatusPreview(out, preview)

	if len(preview.Refusals) > 0 {
		_, _ = fmt.Fprintln(out, "q-core refuses to force the status:")
		for _, refusal := range preview.Refusals {
			_, _ = fmt.Fprintf(out, "- %s: %s\n", withoutHiddenCharacters(refusal.Code), withoutHiddenCharacters(refusal.Message))
		}
		return fmt.Errorf("the status of cluster %s was not forced", input.clusterID)
	}

	_, _ = fmt.Fprintf(out, "%-21s%s\n", "Reason:", input.reason)
	_, _ = fmt.Fprintln(out, "Warning: the reason shows in the customer's audit log. It must hold no ticket link, no other customer's name and no secret.")
	if input.status == "FAILED" && !preview.IsClusterDeployed {
		_, _ = fmt.Fprintln(out, "Warning: this cluster was never deployed. Once FAILED, it is a target of \"qovery admin delete-cluster-undeployed-in-error\" and of the failed-cluster owner email until it is redeployed.")
	}
	_, _ = fmt.Fprintf(out, "Do you want to force the status %s on cluster %s?\n", input.status, input.clusterID)
	if !confirm() {
		_, _ = fmt.Fprintln(out, "Exiting: Validation failed")
		return nil
	}

	result, err := api.force(ctx, input.clusterID, forceClusterStatusRequest{Status: input.status, Reason: input.reason})
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "Status written: %s (was %s) on deployment %s\n", result.StatusWritten, result.PreviousStatus, result.DeploymentID)
	_, _ = fmt.Fprintf(out, "Steps run: %s\n", stepsOrNone(result.ReplayedSteps))
	nextStep, deploys := forceClusterStatusNextStep(input.clusterID, result.StatusWritten)
	if slices.Contains(preview.ReplaySteps, releaseQueuedDeploymentsStep) && !slices.Contains(result.ReplayedSteps, releaseQueuedDeploymentsStep) {
		warning := "Warning: the queued environment deployments of this cluster were not released."
		if deploys {
			warning += " Deploying the cluster (next step) releases them."
		}
		_, _ = fmt.Fprintln(out, warning)
	}
	_, _ = fmt.Fprintln(out, nextStep)
	return nil
}

// forceClusterStatusNextStep says whether the next step deploys the cluster: never after a stop or a
// delete, since a deploy would undo what the customer asked for.
func forceClusterStatusNextStep(clusterID string, statusWritten string) (string, bool) {
	switch statusWritten {
	case "RUNNING", "FAILED":
		currentStatus := "DEPLOYED"
		if statusWritten == "FAILED" {
			currentStatus = "DEPLOYMENT_ERROR"
		}
		return fmt.Sprintf("Next step: qovery admin cluster deploy -f ClusterId=%s -f CurrentStatus=%s --disable-dry-run", clusterID, currentStatus), true
	case "STOP_ERROR":
		return "Next step: stop the cluster again, from the Console. Don't deploy it: its last run was a stop.", false
	case "DELETE_ERROR":
		return "Next step: delete the cluster again, from the Console. Don't deploy it: its last run was a delete.", false
	default:
		return fmt.Sprintf("Next step: check the cluster in the Console before any deploy: q-core wrote the status %s.", statusWritten), false
	}
}

// withoutHiddenCharacters keeps customer-controlled text from moving the cursor, recoloring the terminal
// or reordering and hiding what the operator reads (bidi and zero-width format characters).
func withoutHiddenCharacters(text string) string {
	return strings.Map(func(r rune) rune {
		if isHiddenCharacter(r) {
			return -1
		}
		return r
	}, text)
}

func isHiddenCharacter(r rune) bool {
	return unicode.IsControl(r) || isHiddenFormatCharacter(r)
}

func isHiddenFormatCharacter(r rune) bool {
	return (r >= 0x200B && r <= 0x200F) || (r >= 0x202A && r <= 0x202E) || (r >= 0x2060 && r <= 0x2064) ||
		(r >= 0x2066 && r <= 0x2069) || r == 0xFEFF
}

func printForceClusterStatusPreview(out io.Writer, preview *forceClusterStatusPreview) {
	lines := [][2]string{
		{"Cluster:", fmt.Sprintf("%s (%s)", withoutHiddenCharacters(preview.ClusterName), preview.ClusterID)},
		{"Organization:", fmt.Sprintf("%s (%s)", withoutHiddenCharacters(preview.OrganizationName), preview.OrganizationID)},
		{"Deployment:", preview.DeploymentID},
		{"Current status:", preview.CurrentStatus},
		{"Desired status:", preview.DesiredStatus},
		{"Dry run:", yesNo(preview.IsDryRun)},
		{"Operation:", valueOr(preview.Operation, "unknown")},
		{"Deployed once:", yesNo(preview.IsClusterDeployed)},
		{"Reached an engine:", yesNo(preview.Dispatched)},
		{"Last activity:", preview.LastActivityAt},
		{"Force allowed after:", preview.AllowedAfter},
		{"Status to write:", valueOr(preview.WouldWrite, "none")},
		{"Steps to run:", stepsOrNone(preview.ReplaySteps)},
	}
	for _, line := range lines {
		_, _ = fmt.Fprintf(out, "%-21s%s\n", line[0], line[1])
	}
}

func yesNo(value bool) string {
	if value {
		return "yes"
	}
	return "no"
}

func valueOr(value *string, fallback string) string {
	if value == nil || *value == "" {
		return fallback
	}
	return *value
}

func stepsOrNone(steps []string) string {
	if len(steps) == 0 {
		return "none"
	}
	return strings.Join(steps, ", ")
}

func init() {
	adminClusterCmd.AddCommand(adminClusterForceStatusCmd)
	flags := adminClusterForceStatusCmd.Flags()
	flags.StringVar(&adminClusterForceStatusClusterID, "cluster-id", "", "ID of the cluster whose latest deployment is stuck")
	flags.StringVar(&adminClusterForceStatusStatus, "status", "", "Status to force: FAILED (preferred) or RUNNING")
	flags.StringVar(&adminClusterForceStatusReason, "reason", "", "Why the status is forced, shown in the customer's audit log")
	_ = adminClusterForceStatusCmd.MarkFlagRequired("cluster-id")
	_ = adminClusterForceStatusCmd.MarkFlagRequired("status")
	_ = adminClusterForceStatusCmd.MarkFlagRequired("reason")
}
