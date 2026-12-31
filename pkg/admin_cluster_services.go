package pkg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/fatih/color"
	"github.com/qovery/qovery-client-go"

	"github.com/qovery/qovery-cli/utils"
)

//
// DTO

type ListOfClustersEligibleToUpdate struct {
	Results []ClusterDetails
}
type ClusterDetails struct {
	OrganizationId        string `json:"organization_id"`
	OrganizationName      string `json:"organization_name"`
	OrganizationPlan      string `json:"organization_plan"`
	ClusterId             string `json:"cluster_id"`
	ClusterName           string `json:"cluster_name"`
	ClusterType           string `json:"cluster_type"`
	ClusterCreatedAt      string `json:"cluster_created_at"`
	ClusterLastDeployedAt string `json:"cluster_last_deployed_at"`
	ClusterK8sVersion     string `json:"cluster_k8s_version"`
	Mode                  string `json:"mode"`
	IsProduction          bool   `json:"is_production"`
	CurrentStatus         string `json:"current_status"`
	HasKarpenter          bool   `json:"has_karpenter"`
	HasPendingUpdate      bool   `json:"has_pending_update"`
	HasMetricsFeature     bool   `json:"has_metrics_feature"`
}

// PrintClustersTable global method to output clusters table
func PrintClustersTable(clusters []ClusterDetails) error {
	var data [][]string

	utils.Println("")
	for _, cluster := range clusters {
		data = append(data, []string{
			cluster.OrganizationId,
			cluster.OrganizationName,
			cluster.OrganizationPlan,
			cluster.ClusterId,
			cluster.ClusterName,
			cluster.ClusterType,
			cluster.ClusterK8sVersion,
			cluster.Mode,
			strconv.FormatBool(cluster.IsProduction),
			cluster.CurrentStatus,
			strconv.FormatBool(cluster.HasKarpenter),
			strconv.FormatBool(cluster.HasMetricsFeature),
			cluster.ClusterCreatedAt,
			cluster.ClusterLastDeployedAt,
			strconv.FormatBool(cluster.HasPendingUpdate),
		})
	}

	err := utils.PrintTable([]string{
		"OrganizationId",
		"OrganizationName",
		"OrganizationPlan",
		"ClusterId",
		"ClusterName",
		"ClusterType",
		"ClusterK8sVersion",
		"Mode",
		"IsProduction",
		"CurrentStatus",
		"HasKarpenter",
		"HasMetricsFeature",
		"ClusterCreatedAt",
		"ClusterLastDeployedAt",
		"HasPendingUpdate",
	}, data)
	if err != nil {
		return fmt.Errorf("cannot print clusters %s", err)
	}
	return nil
}

// Service to list clusters
var allowedFilterProperties = map[string]bool{
	"OrganizationId":    true,
	"OrganizationName":  true,
	"OrganizationPlan":  true,
	"ClusterId":         true,
	"ClusterName":       true,
	"ClusterType":       true,
	"ClusterK8sVersion": true,
	"CurrentStatus":     true,
	"Mode":              true,
	"IsProduction":      true,
	"HasKarpenter":      true,
	"HasPendingUpdate":  true,
	"HasMetricsFeature": true,
}

type AdminClusterListService interface {
	SelectClusters() ([]ClusterDetails, error)
}

type AdminClusterListServiceImpl struct {
	// Filters based on ClusterDetails struct fields (reflection is used to filter fields)
	Filters map[string]string
}

func NewAdminClusterListServiceImpl(filters map[string]string) (*AdminClusterListServiceImpl, error) {
	if len(filters) > 0 {
		for key := range filters {
			_, keyIsPresent := allowedFilterProperties[key]
			if !keyIsPresent {
				keys := make([]string, len(allowedFilterProperties))
				i := 0
				for k := range allowedFilterProperties {
					keys[i] = k
					i++
				}
				return nil, fmt.Errorf("Filter property '%s' not available: valid values are: "+strings.Join(keys, ", "), key)
			}
		}
	}

	return &AdminClusterListServiceImpl{
		Filters: filters,
	}, nil
}

func (service AdminClusterListServiceImpl) SelectClusters() ([]ClusterDetails, error) {
	clustersFetched, err := service.fetchClustersEligibleToUpdate()
	if err != nil {
		return nil, err
	}
	clusters := service.filterByPredicates(clustersFetched, service.Filters)
	return clusters, nil
}

func UpdateClusterDomainName(clusterId string, domain string) error {
	// Validate inputs
	if clusterId == "" {
		return fmt.Errorf("clusterId cannot be empty")
	}
	if domain == "" {
		return fmt.Errorf("domain cannot be empty")
	}

	tokenType, token, err := utils.GetAccessToken(false)
	if err != nil {
		return fmt.Errorf("failed to get access token: %w", err)
	}

	// Build URL with proper escaping
	u, err := url.Parse(utils.GetAdminUrl())
	if err != nil {
		return fmt.Errorf("invalid admin URL: %w", err)
	}
	u.Path = path.Join(u.Path, "cluster", clusterId, "domain")
	q := u.Query()
	q.Set("name", domain)
	u.RawQuery = q.Encode()

	// Use PATCH or PUT for update operations
	req, err := http.NewRequest(http.MethodPut, u.String(), nil)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", utils.GetAuthorizationHeaderValue(tokenType, token))
	req.Header.Set("Content-Type", "application/json")

	// Create client with timeout
	client := &http.Client{
		Timeout: 30 * time.Second,
	}

	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer func() { _ = res.Body.Close() }()

	// Check status code
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusNoContent {
		return fmt.Errorf("failed to update cluster domain (status=%d)",
			res.StatusCode)
	}

	return nil
}

func UpdateClusterDnsProvider(
	clusterId string,
	domain string,
	provider string,
	cloudflareEmail string,
	cloudflareToken string,
	cloudflareProxied bool,
	qoveryApiUrl string,
	route53AccessKeyId string,
	route53SecretAccessKey string,
	route53Region string,
	route53HostedZoneId string,
) error {
	// Validate inputs
	if clusterId == "" {
		return fmt.Errorf("clusterId cannot be empty")
	}
	if domain == "" {
		return fmt.Errorf("domain cannot be empty")
	}
	if provider == "" {
		return fmt.Errorf("provider cannot be empty")
	}

	tokenType, token, err := utils.GetAccessToken(false)
	if err != nil {
		return fmt.Errorf("failed to get access token: %w", err)
	}

	// Build the request body based on the provider
	type CloudflareCredentials struct {
		Email     string `json:"email"`
		Token     string `json:"token"`
		IsProxied bool   `json:"is_proxied"`
	}

	type QoveryCredentials struct {
		ApiUrl string `json:"api_url"`
	}

	type Route53Credentials struct {
		AwsAccessKeyId     string  `json:"aws_access_key_id"`
		AwsSecretAccessKey string  `json:"aws_secret_access_key"`
		AwsRegion          string  `json:"aws_region"`
		HostedZoneId       *string `json:"hosted_zone_id,omitempty"`
	}

	type UpdateDnsProviderRequest struct {
		Domain     string                 `json:"domain"`
		Cloudflare *CloudflareCredentials `json:"cloudflare,omitempty"`
		Qovery     *QoveryCredentials     `json:"qovery,omitempty"`
		Route53    *Route53Credentials    `json:"route53,omitempty"`
	}

	requestBody := UpdateDnsProviderRequest{
		Domain: domain,
	}

	switch provider {
	case "cloudflare":
		requestBody.Cloudflare = &CloudflareCredentials{
			Email:     cloudflareEmail,
			Token:     cloudflareToken,
			IsProxied: cloudflareProxied,
		}
	case "qovery":
		requestBody.Qovery = &QoveryCredentials{
			ApiUrl: qoveryApiUrl,
		}
	case "route53":
		creds := Route53Credentials{
			AwsAccessKeyId:     route53AccessKeyId,
			AwsSecretAccessKey: route53SecretAccessKey,
			AwsRegion:          route53Region,
		}
		if route53HostedZoneId != "" {
			creds.HostedZoneId = &route53HostedZoneId
		}
		requestBody.Route53 = &creds
	default:
		return fmt.Errorf("invalid provider: %s", provider)
	}

	// Marshal request body to JSON
	bodyBytes, err := json.Marshal(requestBody)
	if err != nil {
		return fmt.Errorf("failed to marshal request body: %w", err)
	}

	// Build URL
	u, err := url.Parse(utils.GetAdminUrl())
	if err != nil {
		return fmt.Errorf("invalid admin URL: %w", err)
	}
	u.Path = path.Join(u.Path, "cluster", clusterId, "updateDnsProvider")

	// Create request
	req, err := http.NewRequest(http.MethodPut, u.String(), bytes.NewBuffer(bodyBytes))
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Authorization", utils.GetAuthorizationHeaderValue(tokenType, token))
	req.Header.Set("Content-Type", "application/json")

	// Create client with timeout
	client := &http.Client{
		Timeout: 30 * time.Second,
	}

	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer func() { _ = res.Body.Close() }()

	// Check status code
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusNoContent {
		bodyBytes, _ := io.ReadAll(res.Body)
		return fmt.Errorf("failed to update DNS provider (status=%d): %s",
			res.StatusCode, string(bodyBytes))
	}

	return nil
}

func (service AdminClusterListServiceImpl) fetchClustersEligibleToUpdate() ([]ClusterDetails, error) {
	tokenType, token, err := utils.GetAccessToken(false)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequest(http.MethodGet, utils.GetAdminUrl()+"/listClustersEligibleToUpdate", nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Authorization", utils.GetAuthorizationHeaderValue(tokenType, token))
	req.Header.Set("Content-Type", "application/json")

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("cannot fetch clusters (status_code=%d)", res.StatusCode)
	}

	list := ListOfClustersEligibleToUpdate{}
	err = json.NewDecoder(res.Body).Decode(&list)
	if err != nil {
		return nil, err
	}

	return list.Results, nil
}

func (service AdminClusterListServiceImpl) filterByPredicates(clusters []ClusterDetails, filters map[string]string) []ClusterDetails {
	var filteredClusters []ClusterDetails
	for _, cluster := range clusters {
		matchAllFilters := true
		for filterProperty, filterValue := range filters {
			filterValuesSet := service.filterValueToHashSet(filterValue)
			clusterProperty := reflect.Indirect(reflect.ValueOf(cluster)).FieldByName(filterProperty)

			// hack for IsProduction field (boolean needs to be converted to string)
			if filterProperty == "IsProduction" || filterProperty == "HasKarpenter" || filterProperty == "HasPendingUpdate" || filterProperty == "HasMetricsFeature" {
				boolToString := strconv.FormatBool(clusterProperty.Bool())
				if _, ok := filterValuesSet[boolToString]; !ok {
					matchAllFilters = false
				}
			} else {
				if _, ok := filterValuesSet[clusterProperty.String()]; !ok {
					matchAllFilters = false
				}
			}

			if !matchAllFilters {
				break
			}
		}

		if matchAllFilters {
			filteredClusters = append(filteredClusters, cluster)
		}
	}
	return filteredClusters
}

// filterValueToHashSet Actually it's a hashmap but golang has no hashset
func (service AdminClusterListServiceImpl) filterValueToHashSet(filterValue string) map[string]bool {
	splitFilterValue := strings.Split(filterValue, ",")
	hashmap := make(map[string]bool, len(splitFilterValue))

	for _, value := range splitFilterValue {
		hashmap[value] = true
	}

	return hashmap
}

//
// Service to deploy clusters

type ClusterBatchDeployResult struct {
	// ProcessedClusters clusters that have been processed, non matter the final state created
	ProcessedClusters []ClusterDetails
	// PendingClusters clusters in the pending queue (their state were not in ready state)
	PendingClusters []ClusterDetails
	// ClustersWithoutResult clusters tried but whose deployment end is unknown: refused, not confirmed or not started
	ClustersWithoutResult []ClusterDetails
}

type AdminClusterBatchDeployService interface {
	Deploy(clusters []ClusterDetails) (*ClusterBatchDeployResult, error)
	PrintParameters()
}

type AdminClusterBatchDeployServiceImpl struct {
	// DryRunDisabled disable dry run
	DryRunDisabled bool
	// ParallelRun the number of parallel requests to be processed
	ParallelRun int
	// RefreshDelay the delay to fetch cluster status in process
	RefreshDelay int
	// CompleteBatchBeforeContinue to block on N parallel runs to be processed: true = 'batch' mode / false = 'on-the-fly' mode
	CompleteBatchBeforeContinue bool
	// UpgradeClusterNewK8sVersion indicates next version to trigger a cluster upgrade
	UpgradeClusterNewK8sVersion *string
	// UpgradeMode indicates if the cluster needs to be upgraded
	UpgradeMode bool
	// NoConfirm do not prompt for any confirmation
	NoConfirm bool
	// Timeout the time each cluster deployment is waited for, from its start
	Timeout time.Duration
	// MaxDuration the budget of the whole run, 0 for none
	MaxDuration time.Duration

	now         func() time.Time
	sleep       func(time.Duration)
	readHistory func(qoveryClient **qovery.APIClient, cluster ClusterDetails, timeout time.Duration) (*clusterDeploymentHistory, error)
}

func NewAdminClusterBatchDeployServiceImpl(
	dryRun bool,
	parallelRun int,
	refreshDelay int,
	executionMode string,
	newK8sversionStr string,
	noConfirm bool,
	timeout time.Duration,
	maxDuration time.Duration,
) (*AdminClusterBatchDeployServiceImpl, error) {
	// set at least 1 parallel run
	if parallelRun < 1 {
		parallelRun = 1
	}
	if parallelRun > 20 && !noConfirm {
		utils.Println("")
		utils.Println(fmt.Sprintf("Please increase the cluster engine autoscaler to %d, then type 'yes' to continue", parallelRun))
		validated := utils.Validate("autoscaler-increase")
		if !validated {
			utils.Println("Exiting")
			return nil, fmt.Errorf("exit on autoscaler validation failed")
		}
		utils.Println("")
	}

	var newK8sVersion *string = nil
	upgradeMode := false
	if newK8sversionStr != "" {
		newK8sVersion = &newK8sversionStr
		upgradeMode = true
	}

	completeBatchBeforeContinue := executionMode != "on-the-fly" || upgradeMode

	return &AdminClusterBatchDeployServiceImpl{
		DryRunDisabled:              dryRun,
		ParallelRun:                 parallelRun,
		RefreshDelay:                refreshDelay,
		CompleteBatchBeforeContinue: completeBatchBeforeContinue,
		UpgradeClusterNewK8sVersion: newK8sVersion,
		UpgradeMode:                 upgradeMode,
		Timeout:                     timeout,
		MaxDuration:                 maxDuration,
		now:                         time.Now,
		sleep:                       time.Sleep,
		readHistory:                 readClusterDeploymentHistory,
	}, nil
}

func (service AdminClusterBatchDeployServiceImpl) PrintParameters() {
	utils.Println("-------------------------------------------")
	utils.Println(fmt.Sprintf("- DryRunDisabled: %t", service.DryRunDisabled))
	utils.Println(fmt.Sprintf("- ParallelRun: %d", service.ParallelRun))
	utils.Println(fmt.Sprintf("- RefreshDelay: %d seconds", service.RefreshDelay))
	utils.Println(fmt.Sprintf("- BatchMode: %t", service.CompleteBatchBeforeContinue))
	if service.UpgradeMode {
		utils.Println(fmt.Sprintf("- UpgradeMode: true (NewK8sVersion = %s)", *service.UpgradeClusterNewK8sVersion))
	} else {
		utils.Println("- UpgradeMode: false")
	}
	utils.Println(fmt.Sprintf("- Timeout: %s", service.Timeout))
	if service.MaxDuration > 0 {
		utils.Println(fmt.Sprintf("- MaxDuration: %s", service.MaxDuration))
	} else {
		utils.Println("- MaxDuration: off")
	}
	utils.Println("-------------------------------------------")
}

func getQoveryClient() (*qovery.APIClient, error) {
	tokenType, token, err := utils.GetAccessToken(false)
	if err != nil {
		return nil, err
	}
	return utils.GetQoveryClient(tokenType, token), nil
}

func (service AdminClusterBatchDeployServiceImpl) Deploy(clusters []ClusterDetails) (*ClusterBatchDeployResult, error) {
	if !service.DryRunDisabled {
		utils.Println("dry-run-disabled is false: trigger cluster deployment dry-run mode (no changes will be made)")
	}
	if service.UpgradeMode && !service.DryRunDisabled {
		utils.Println("dry-run-disabled is false: skip cluster upgrade")
		result := &ClusterBatchDeployResult{}
		for _, cluster := range clusters {
			cluster.CurrentStatus = "UPGRADE_SKIPPED"
			result.ClustersWithoutResult = append(result.ClustersWithoutResult, cluster)
		}
		utils.Println("No more deployment to process")
		return result, nil
	}

	run := &clusterDeployRun{service: service, startedAt: service.now()}
	next := 0
	for {
		if run.budgetReached() {
			run.endAtBudget(clusters[next:])
			break
		}
		qoveryClient, err := getQoveryClient()
		if err != nil {
			return nil, err
		}
		run.client = qoveryClient

		timedOut := run.timedOutCount()
		freeSlots := service.ParallelRun - len(run.following)
		startClusters := next < len(clusters) && freeSlots > 0
		// in 'batch' mode, the next batch waits for the clusters still within their deadline
		if service.CompleteBatchBeforeContinue && next > 0 {
			if len(run.following) > timedOut {
				startClusters = false
			} else if startClusters {
				if timedOut > 0 {
					utils.Println(fmt.Sprintf("Timed out and still running server-side: %d, each keeping its slot", timedOut))
				}
				utils.Println(fmt.Sprintf("Do you want to continue next batch of %d deployments ?", service.ParallelRun))
				validated := utils.Validate("deploy")
				if !validated {
					utils.Println("Exiting")
					return nil, fmt.Errorf("user stopped the command after batch terminated")
				}
			}
		}
		if next < len(clusters) && freeSlots <= 0 && timedOut == len(run.following) {
			utils.Println("Every slot is held by a timed-out cluster: waiting for one to end")
		}

		if startClusters {
			for i := 0; i < freeSlots && next < len(clusters); i++ {
				tried, err := run.start(clusters[next])
				if err != nil {
					return nil, err
				}
				if !tried {
					break
				}
				next++
			}
			if run.budgetReached() {
				continue
			}
		}

		// sleep some time before fetching statuses
		utils.Println(fmt.Sprintf("Checking clusters' status in %d seconds", service.RefreshDelay))
		service.sleep(run.withinBudget(time.Duration(service.RefreshDelay) * time.Second))

		var stillFollowing []*clusterFollow
		for _, follow := range run.following {
			if run.budgetReached() {
				stillFollowing = append(stillFollowing, follow)
				continue
			}
			ended, err := run.check(follow)
			if err != nil {
				return nil, err
			}
			if !ended {
				stillFollowing = append(stillFollowing, follow)
			}
		}
		run.following = stillFollowing

		// a timed-out cluster is never waited for once nothing is left to start
		if next == len(clusters) && run.timedOutCount() == len(run.following) {
			break
		}
	}
	for _, follow := range run.following {
		follow.cluster.CurrentStatus = "TIMED_OUT"
		run.result.ClustersWithoutResult = append(run.result.ClustersWithoutResult, follow.cluster)
	}

	utils.Println("No more deployment to process")

	return &run.result, nil
}

// clusterDeployRun is the state of one Deploy call
type clusterDeployRun struct {
	service   AdminClusterBatchDeployServiceImpl
	client    *qovery.APIClient
	startedAt time.Time
	// triggeredBy is the user q-core records for this run's deployments, learnt from the first row whose id came from a start
	triggeredBy string
	// following clusters started and not ended, in trigger order
	following []*clusterFollow
	result    ClusterBatchDeployResult
}

// clusterFollow is a started cluster whose deployment is followed in its deployment history
type clusterFollow struct {
	cluster ClusterDetails
	// deploymentID is empty until known
	deploymentID string
	// idFromStart the start response gave the deployment id
	idFromStart bool
	// startErr why the start gave no deployment id
	startErr error
	// startUnconfirmed a start with no id that may have run unknown to the command; otherwise, a start answered with no id
	startUnconfirmed bool
	baseline         clusterBaseline
	postedAt         time.Time
	deadline         time.Time
	timedOut         bool
	// missedReads successful history reads in a row without the followed or a matching row
	missedReads      int
	lastActionStatus string
}

func clusterLogPrefix(cluster ClusterDetails) string {
	return fmt.Sprintf("[Organization '%s' - Cluster '%s']", cluster.OrganizationName, cluster.ClusterName)
}

func (follow *clusterFollow) deploymentName() string {
	if follow.deploymentID == "" {
		return "its deployment"
	}
	return "deployment " + follow.deploymentID
}

func (run *clusterDeployRun) budgetReached() bool {
	return run.service.MaxDuration > 0 && run.service.now().Sub(run.startedAt) >= run.service.MaxDuration
}

// withinBudget shortens d to the budget left
func (run *clusterDeployRun) withinBudget(d time.Duration) time.Duration {
	if run.service.MaxDuration <= 0 {
		return d
	}
	return max(min(d, run.service.MaxDuration-run.service.now().Sub(run.startedAt)), 0)
}

func (run *clusterDeployRun) timedOutCount() int {
	count := 0
	for _, follow := range run.following {
		if follow.timedOut {
			count++
		}
	}
	return count
}

func (run *clusterDeployRun) endWithoutResult(cluster ClusterDetails, status string, line string) {
	utils.Println(fmt.Sprintf("%s - %s", clusterLogPrefix(cluster), line))
	cluster.CurrentStatus = status
	run.result.ClustersWithoutResult = append(run.result.ClustersWithoutResult, cluster)
}

func (run *clusterDeployRun) endAtBudget(notStarted []ClusterDetails) {
	budget := run.service.MaxDuration
	for _, follow := range run.following {
		if follow.timedOut {
			follow.cluster.CurrentStatus = "TIMED_OUT"
			run.result.ClustersWithoutResult = append(run.result.ClustersWithoutResult, follow.cluster)
			continue
		}
		run.endWithoutResult(follow.cluster, "TIMED_OUT", fmt.Sprintf("Cluster timed out: whole-run budget of %s reached, %s still runs server-side, not started again", budget, follow.deploymentName()))
	}
	run.following = nil
	for _, cluster := range notStarted {
		run.endWithoutResult(cluster, "NOT_STARTED", fmt.Sprintf("Not started: whole-run budget of %s reached", budget))
	}
}

// start starts a cluster deployment when the cluster is not busy. tried is false when the budget ran out first: the
// cluster is left to the not-started ones. The error is a failure to get an access token.
func (run *clusterDeployRun) start(cluster ClusterDetails) (tried bool, err error) {
	service := run.service
	prefix := clusterLogPrefix(cluster)
	if run.budgetReached() {
		return false, nil
	}
	status, err := readClusterStatus(&run.client, cluster, run.withinBudget(clusterReadTimeout))
	var tokenErr *clusterTokenError
	switch {
	case errors.As(err, &tokenErr):
		return false, tokenErr.err
	case err != nil:
		run.endWithoutResult(cluster, "NOT_STARTED", fmt.Sprintf("Not started: cannot read the cluster status: %s", err))
		return true, nil
	case !utils.IsTerminalClusterState(qovery.ClusterStateEnum(status)):
		utils.Println(fmt.Sprintf("%s - Cluster's state is '%s' (not a terminal state), sending it to waiting queue to be processed later", prefix, status))
		run.result.PendingClusters = append(run.result.PendingClusters, cluster)
		return true, nil
	}

	if run.budgetReached() {
		return false, nil
	}
	history, err := service.readHistory(&run.client, cluster, run.withinBudget(clusterReadTimeout))
	switch {
	case errors.As(err, &tokenErr):
		return false, tokenErr.err
	case err != nil:
		run.endWithoutResult(cluster, "NOT_STARTED", fmt.Sprintf("Not started: cannot read the deployment history: %s", err))
		return true, nil
	}
	// a run still in the history, a dry run in particular, may not show in the cluster status
	newest := newestClusterDeployment(history.rows)
	if newest != nil {
		if _, final := clusterDeploymentEnd(newest.actionStatus); !final {
			state := newest.status
			if state == "" {
				state = newest.actionStatus
			}
			utils.Println(fmt.Sprintf("%s - Cluster's state is '%s' (not a terminal state), sending it to waiting queue to be processed later", prefix, state))
			run.result.PendingClusters = append(run.result.PendingClusters, cluster)
			return true, nil
		}
	}

	if run.budgetReached() {
		return false, nil
	}
	utils.Println(fmt.Sprintf("%s - Starting deployment - https://console.qovery.com/organization/%s/cluster/%s/cluster-logs", prefix, cluster.OrganizationId, cluster.ClusterId))
	postedAt := service.now()
	follow := &clusterFollow{
		baseline: clusterBaseline{newest: newest, serverTime: history.serverTime},
		postedAt: postedAt,
		deadline: postedAt.Add(service.Timeout),
	}
	var start clusterStart
	var deploymentID string
	if service.UpgradeMode {
		start, err = service.upgradeCluster(&run.client, cluster.ClusterId)
	} else {
		start, deploymentID, err = service.deployCluster(cluster.ClusterId, service.DryRunDisabled)
	}
	switch start {
	case clusterStartTokenError:
		return false, err
	case clusterStartRefused:
		utils.Println(color.RedString("%s - Error on deploy: %s ", prefix, err))
		cluster.CurrentStatus = "TRIGGER_REFUSED"
		run.result.ClustersWithoutResult = append(run.result.ClustersWithoutResult, cluster)
		return true, nil
	case clusterStartUnconfirmed:
		follow.startErr = err
		follow.startUnconfirmed = true
	case clusterStarted:
		switch {
		case service.UpgradeMode:
			follow.startErr = errors.New("the upgrade response has no deployment id and no new deployment of the cluster matches it")
			follow.startUnconfirmed = true
		case deploymentID == "":
			follow.startErr = errors.New("the start response has no deployment id and no new deployment of the cluster matches it")
		default:
			follow.deploymentID = deploymentID
			follow.idFromStart = true
			utils.Println(fmt.Sprintf("%s - Following deployment %s", prefix, deploymentID))
		}
	}
	cluster.CurrentStatus = "DEPLOYING"
	follow.cluster = cluster
	run.following = append(run.following, follow)
	return true, nil
}

// check reads the cluster's deployment history once and ends the cluster when its deployment ended. The deadline is
// checked after the read, so that a final read wins. The error is a failure to get an access token.
func (run *clusterDeployRun) check(follow *clusterFollow) (ended bool, err error) {
	prefix := clusterLogPrefix(follow.cluster)
	history, err := run.service.readHistory(&run.client, follow.cluster, run.withinBudget(clusterReadTimeout))
	var tokenErr *clusterTokenError
	var goneErr *clusterHistoryGoneError
	switch {
	case errors.As(err, &tokenErr):
		return false, tokenErr.err
	case errors.As(err, &goneErr) && follow.deploymentID == "":
		utils.Println(fmt.Sprintf("%s - Cannot read the deployment history: %s", prefix, err))
		run.endWithoutDeploymentID(follow)
		return true, nil
	case errors.As(err, &goneErr):
		run.endWithoutResult(follow.cluster, "RESULT_UNAVAILABLE", fmt.Sprintf("No result for %s: cannot read the deployment history: %s", follow.deploymentName(), err))
		return true, nil
	case err != nil:
		utils.Println(fmt.Sprintf("%s - Cannot read the deployment history, trying again at the next check: %s", prefix, err))
	default:
		if run.follow(follow, history.rows) {
			return true, nil
		}
	}
	if !follow.timedOut && !run.service.now().Before(follow.deadline) {
		follow.timedOut = true
		utils.Println(fmt.Sprintf("%s - Cluster timed out after %s: %s still runs server-side, not started again", prefix, run.service.Timeout, follow.deploymentName()))
	}
	return false, nil
}

// follow ends the cluster by its deployment's row once final; ended is false while the deployment still runs
func (run *clusterDeployRun) follow(follow *clusterFollow, rows []clusterDeploymentRow) (ended bool) {
	prefix := clusterLogPrefix(follow.cluster)
	if follow.deploymentID == "" {
		match := findOwnNewClusterDeployment(rows, follow.baseline, follow.postedAt, !run.service.DryRunDisabled, run.triggeredBy)
		if match == nil {
			follow.missedReads++
			if follow.missedReads >= 2 {
				run.endWithoutDeploymentID(follow)
				return true
			}
			return false
		}
		follow.deploymentID = match.deploymentID
		follow.missedReads = 0
		utils.Println(fmt.Sprintf("%s - Following deployment %s, found in the deployment history", prefix, follow.deploymentID))
	}

	row := findClusterDeployment(rows, follow.deploymentID)
	if row == nil {
		follow.missedReads++
		if follow.missedReads >= 2 {
			run.endWithoutResult(follow.cluster, "RESULT_UNAVAILABLE", fmt.Sprintf("No result for %s: it is no longer in the cluster's deployment history", follow.deploymentName()))
			return true
		}
		return false
	}
	follow.missedReads = 0
	if follow.idFromStart && run.triggeredBy == "" && row.triggeredBy != nil {
		run.triggeredBy = *row.triggeredBy
	}

	status, final := clusterDeploymentEnd(row.actionStatus)
	switch {
	case !final:
		if row.actionStatus != follow.lastActionStatus {
			follow.lastActionStatus = row.actionStatus
			utils.Println(fmt.Sprintf("%s - Deployment %s is still running (action status '%s')", prefix, follow.deploymentID, row.actionStatus))
		}
		return false
	case status == "RESULT_UNAVAILABLE":
		run.endWithoutResult(follow.cluster, status, fmt.Sprintf("No result for %s: its action status is NEVER", follow.deploymentName()))
	default:
		follow.cluster.CurrentStatus = status
		utils.Println(clusterStatusColor(status).Sprintf("%s - Cluster deployed with '%s' status ", prefix, status))
		run.result.ProcessedClusters = append(run.result.ProcessedClusters, follow.cluster)
	}
	return true
}

// endWithoutDeploymentID ends a start with no deployment id whose deployment was not found
func (run *clusterDeployRun) endWithoutDeploymentID(follow *clusterFollow) {
	if follow.startUnconfirmed {
		run.endWithoutResult(follow.cluster, "START_UNCONFIRMED", fmt.Sprintf("Start not confirmed: %s; it may run server-side, not started again", follow.startErr))
		return
	}
	run.endWithoutResult(follow.cluster, "RESULT_UNAVAILABLE", fmt.Sprintf("No result for %s: %s", follow.deploymentName(), follow.startErr))
}

// clusterTokenError is a failure to get an access token: it ends the whole command, not one cluster
type clusterTokenError struct {
	err error
}

func (e *clusterTokenError) Error() string {
	return e.err.Error()
}

// readClusterStatus reads the cluster status, with one sign-in and retry on a 401, each request bounded by timeout.
// A failure to get a new access token is returned as a *clusterTokenError.
func readClusterStatus(qoveryClient **qovery.APIClient, cluster ClusterDetails, timeout time.Duration) (string, error) {
	var tokenErr error
	clusterStatus, response, err := RetryQoveryClientApiRequestOnUnauthorized(func(needToRefetchClient bool) (*qovery.ClusterStatus, *http.Response, error) {
		if needToRefetchClient {
			client, errQoveryClient := getQoveryClient()
			if errQoveryClient != nil {
				tokenErr = errQoveryClient
				return nil, nil, errQoveryClient
			}
			*qoveryClient = client
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		return (*qoveryClient).ClustersAPI.GetClusterStatus(ctx, cluster.OrganizationId, cluster.ClusterId).Execute()
	})
	switch {
	case tokenErr != nil:
		return "", &clusterTokenError{err: tokenErr}
	case err != nil:
		return "", err
	case response == nil:
		return "", errors.New("no response")
	case response.StatusCode > 200:
		return "", fmt.Errorf("unexpected status %s", response.Status)
	case clusterStatus == nil:
		return "", errors.New("empty response body")
	}
	return fmt.Sprintf("%v", clusterStatus.Status), nil // only solution to get the underlying enum's string value
}

// clusterStatusColor returns the color of the line that ends a cluster deployment, so
// successes and failures stand out in a long batch log. fatih/color prints plain text
// when stdout is not a terminal, NO_COLOR is set or TERM=dumb.
func clusterStatusColor(status string) *color.Color {
	switch {
	case status == string(qovery.CLUSTERSTATEENUM_DEPLOYED),
		status == string(qovery.CLUSTERSTATEENUM_READY),
		status == string(qovery.CLUSTERSTATEENUM_RESTARTED):
		return color.New(color.FgGreen)
	// INTERNAL_ERROR is not in the enum but the API can return it
	case strings.HasSuffix(status, "ERROR"),
		status == string(qovery.CLUSTERSTATEENUM_INVALID_CREDENTIALS):
		return color.New(color.FgRed)
	default:
		// stopped, canceled or deleted: the deployment did not fail, but did not deploy either
		return color.New(color.FgYellow)
	}
}

// clusterStart is how the request that starts a cluster deployment or upgrade ended
type clusterStart int

const (
	clusterStarted clusterStart = iota
	// clusterStartRefused the API refused it with a 4xx: nothing runs
	clusterStartRefused
	// clusterStartUnconfirmed no answer (network error, timeout) or a 5xx: the deployment may run server-side
	clusterStartUnconfirmed
	// clusterStartTokenError no access token to send the request: the command stops
	clusterStartTokenError
)

const clusterStartTimeout = 60 * time.Second

// startNotAccepted is how a non-200 answer to the start ends it: a 5xx may come from a gateway in front of a
// deployment q-core started
func startNotAccepted(statusCode int) clusterStart {
	if statusCode >= http.StatusInternalServerError {
		return clusterStartUnconfirmed
	}
	return clusterStartRefused
}

func (service AdminClusterBatchDeployServiceImpl) deployCluster(clusterId string, dryRunDisabled bool) (clusterStart, string, error) {
	return startClusterDeployment(utils.GetAdminUrl()+"/cluster/deploy/"+clusterId, dryRunDisabled, clusterStartTimeout)
}

// startClusterDeployment sends the deploy request, with one sign-in and retry on a 401. A started deployment comes
// with its id, empty when the response has none.
func startClusterDeployment(url string, dryRunDisabled bool, timeout time.Duration) (clusterStart, string, error) {
	response, err := postClusterDeployment(url, dryRunDisabled, timeout)
	if response != nil && response.statusCode == http.StatusUnauthorized {
		requestUserToAuthenticate()
		response, err = postClusterDeployment(url, dryRunDisabled, timeout)
	}
	var tokenErr *clusterTokenError
	switch {
	case errors.As(err, &tokenErr):
		return clusterStartTokenError, "", tokenErr.err
	case err != nil:
		return clusterStartUnconfirmed, "", err
	case response.statusCode != http.StatusOK:
		return startNotAccepted(response.statusCode), "", fmt.Errorf("could not deploy cluster : %s. %s", response.status, string(response.body))
	}
	var deployment struct {
		Id string `json:"id"`
	}
	_ = json.Unmarshal(response.body, &deployment)
	return clusterStarted, deployment.Id, nil
}

type adminResponse struct {
	statusCode int
	status     string
	body       []byte
}

// postClusterDeployment is this command's own copy of execAdminRequest: a timeout, and errors returned instead of exiting.
// A failure to get the access token is returned as a *clusterTokenError.
func postClusterDeployment(url string, dryRunDisabled bool, timeout time.Duration) (*adminResponse, error) {
	tokenType, token, err := utils.GetAccessToken(false)
	if err != nil {
		return nil, &clusterTokenError{err: err}
	}

	body := []byte(`{ "metadata": { "dry_run_deploy": true } }`)
	if dryRunDisabled {
		body = []byte(`{ "metadata": { "dry_run_deploy": false } }`)
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewBuffer(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", utils.GetAuthorizationHeaderValue(tokenType, token))
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{Timeout: timeout}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	result, _ := io.ReadAll(res.Body)
	return &adminResponse{statusCode: res.StatusCode, status: res.Status, body: result}, nil
}

func (service AdminClusterBatchDeployServiceImpl) upgradeCluster(qoveryClient **qovery.APIClient, clusterId string) (clusterStart, error) {
	var tokenErr error
	_, response, err := RetryQoveryClientApiRequestOnUnauthorized(func(needToRefetchClient bool) (*qovery.ClusterStatus, *http.Response, error) {
		if needToRefetchClient {
			client, errQoveryClient := getQoveryClient()
			if errQoveryClient != nil {
				tokenErr = errQoveryClient
				return nil, nil, errQoveryClient
			}
			*qoveryClient = client
		}
		return (*qoveryClient).ClustersAPI.UpgradeCluster(context.Background(), clusterId).Execute()
	})
	switch {
	case tokenErr != nil:
		return clusterStartTokenError, tokenErr
	case response == nil:
		return clusterStartUnconfirmed, err
	case response.StatusCode != http.StatusOK && err != nil:
		return startNotAccepted(response.StatusCode), err
	case response.StatusCode != http.StatusOK:
		return startNotAccepted(response.StatusCode), fmt.Errorf("unexpected status %s", response.Status)
	}
	return clusterStarted, nil
}
