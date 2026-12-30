package pkg

import (
	"bytes"
	"context"
	"encoding/json"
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
}

func NewAdminClusterBatchDeployServiceImpl(
	dryRun bool,
	parallelRun int,
	refreshDelay int,
	executionMode string,
	newK8sversionStr string,
	noConfirm bool,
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

	// store final state of clusters in a hashmap
	var processedClusters []ClusterDetails

	if service.UpgradeClusterNewK8sVersion != nil {
		targetVersion := *service.UpgradeClusterNewK8sVersion
		var alreadyOnVersion []ClusterDetails
		clusters, alreadyOnVersion = splitClustersAlreadyOnVersion(clusters, targetVersion)
		for _, cluster := range alreadyOnVersion {
			utils.Println(fmt.Sprintf("[Organization '%s' - Cluster '%s'] - Already running on version %s, skipping upgrade to %s", cluster.OrganizationName, cluster.ClusterName, cluster.ClusterK8sVersion, targetVersion))
		}
		if len(clusters) == 0 {
			utils.Println("No more deployment to process")
			return &ClusterBatchDeployResult{}, nil
		}
	}
	// store the current status for each cluster deployed, to be able to execute next parallel runs
	currentDeployingClustersByClusterId := make(map[string]ClusterDetails)
	// clusters having a non-terminal state when trying to deploy them
	var pendingClusters []ClusterDetails

	indexCurrentClusterToDeploy := -1
	for {
		// fetch Qovery client
		qoveryClient, err := getQoveryClient()
		if err != nil {
			return nil, err
		}

		// boolean to wait for current batch to continue, according to 'execution-mode' command flag
		waitToTriggerCluster := false
		if service.CompleteBatchBeforeContinue && indexCurrentClusterToDeploy != -1 {
			if len(currentDeployingClustersByClusterId) > 0 {
				waitToTriggerCluster = true
			} else {
				utils.Println(fmt.Sprintf("Do you want to continue next batch of %d deployments ?", service.ParallelRun))
				validated := utils.Validate("deploy")
				if !validated {
					utils.Println("Exiting")
					return nil, fmt.Errorf("user stopped the command after batch terminated")
				}
			}
		}

		// if enough space to start a new cluster deployment
		if !waitToTriggerCluster && len(currentDeployingClustersByClusterId) < service.ParallelRun && indexCurrentClusterToDeploy < len(clusters)-1 {
			// fill the hashmap according to parallel runs
			for i := len(currentDeployingClustersByClusterId); i < service.ParallelRun; i++ {
				indexCurrentClusterToDeploy += 1

				// check status in case a deployment has occurred in the meantime
				cluster := clusters[indexCurrentClusterToDeploy]

				clusterStatus, response, err := RetryQoveryClientApiRequestOnUnauthorized(func(needToRefetchClient bool) (*qovery.ClusterStatus, *http.Response, error) {
					if needToRefetchClient {
						client, errQoveryClient := getQoveryClient()
						if errQoveryClient != nil {
							return nil, nil, errQoveryClient
						}
						qoveryClient = client
					}
					return qoveryClient.ClustersAPI.GetClusterStatus(context.Background(), cluster.OrganizationId, cluster.ClusterId).Execute()
				})
				if response == nil || response.StatusCode > 200 || err != nil {
					return nil, err
				}

				// Trigger a deployment only when the target status is in terminal state
				if utils.IsTerminalClusterState(clusterStatus.Status) {
					utils.Println(fmt.Sprintf("[Organization '%s' - Cluster '%s'] - Starting deployment - https://console.qovery.com/organization/%s/cluster/%s/cluster-logs", cluster.OrganizationName, cluster.ClusterName, cluster.OrganizationId, cluster.ClusterId))
					var err error
					if service.UpgradeClusterNewK8sVersion != nil {
						err = service.upgradeCluster(&qoveryClient, cluster.ClusterId, service.DryRunDisabled)
					} else {
						err = service.deployCluster(cluster.ClusterId, service.DryRunDisabled)
					}
					if err != nil {
						utils.Println(color.RedString("[Organization '%s' - Cluster '%s'] - Error on deploy: %s ", cluster.OrganizationName, cluster.ClusterName, err))
					}
					cluster.CurrentStatus = "DEPLOYING"
					currentDeployingClustersByClusterId[cluster.ClusterId] = cluster
				} else {
					status := fmt.Sprintf("%v", clusterStatus.Status) // only solution to get the underlying enum's string value
					utils.Println(fmt.Sprintf("[Organization '%s' - Cluster '%s'] - Cluster's state is '%s' (not a terminal state), sending it to waiting queue to be processed later", cluster.OrganizationName, cluster.ClusterName, status))
					pendingClusters = append(pendingClusters, cluster)
				}

				// if last cluster has been reached, break
				if indexCurrentClusterToDeploy == len(clusters)-1 {
					break
				}
			}
		}

		// sleep some time before fetching statuses
		utils.Println(fmt.Sprintf("Checking clusters' status in %d seconds", service.RefreshDelay))
		time.Sleep(time.Duration(service.RefreshDelay) * time.Second)

		// wait for clusters statuses
		var clustersToRemoveFromMap []string
		for clusterId, cluster := range currentDeployingClustersByClusterId {
			clusterStatus, response, err := RetryQoveryClientApiRequestOnUnauthorized(func(needToRefetchClient bool) (*qovery.ClusterStatus, *http.Response, error) {
				if needToRefetchClient {
					client, errQoveryClient := getQoveryClient()
					if errQoveryClient != nil {
						return nil, nil, errQoveryClient
					}
					qoveryClient = client
				}
				return qoveryClient.ClustersAPI.GetClusterStatus(context.Background(), cluster.OrganizationId, cluster.ClusterId).Execute()
			})
			if response == nil || response.StatusCode > 200 || err != nil {
				return nil, err
			}

			// set cluster status
			status := fmt.Sprintf("%v", clusterStatus.Status) // only solution to get the underlying enum's string value
			cluster.CurrentStatus = status
			// Mark the deployment as finished only if terminal state OR status is "INTERNAL_ERROR" (specific case)
			if utils.IsTerminalClusterState(clusterStatus.Status) || cluster.CurrentStatus == "INTERNAL_ERROR" {
				utils.Println(clusterStatusColor(status).Sprintf("[Organization '%s' - Cluster '%s'] - Cluster deployed with '%s' status ", cluster.OrganizationName, cluster.ClusterName, status))

				processedClusters = append(processedClusters, cluster)
				clustersToRemoveFromMap = append(clustersToRemoveFromMap, clusterId)
			}
		}

		// remove deployed clusters
		for _, clusterId := range clustersToRemoveFromMap {
			delete(currentDeployingClustersByClusterId, clusterId)
		}

		// check if every cluster has been deployed
		if len(currentDeployingClustersByClusterId) == 0 && indexCurrentClusterToDeploy == len(clusters)-1 {
			break
		}
	}

	utils.Println("No more deployment to process")

	return &ClusterBatchDeployResult{
		ProcessedClusters: processedClusters,
		PendingClusters:   pendingClusters,
	}, nil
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

func (service AdminClusterBatchDeployServiceImpl) deployCluster(clusterId string, dryRunDisabled bool) error {
	adminUrl := utils.GetAdminUrl()
	response := execAdminRequest(adminUrl+"/cluster/deploy/"+clusterId, http.MethodPost, dryRunDisabled, map[string]string{})
	if response.StatusCode == 401 {
		DoRequestUserToAuthenticate(false, true)
		response = execAdminRequest(adminUrl+"/cluster/deploy/"+clusterId, http.MethodPost, dryRunDisabled, map[string]string{})
	}
	if response.StatusCode != 200 {
		result, _ := io.ReadAll(response.Body)
		return fmt.Errorf("could not deploy cluster : %s. %s", response.Status, string(result))
	}
	return nil
}

func (service AdminClusterBatchDeployServiceImpl) upgradeCluster(qoveryClient **qovery.APIClient, clusterId string, dryRunDisabled bool) error {
	if !dryRunDisabled {
		utils.Println("dry-run-disabled is false: skip cluster upgrade")
		return nil
	}

	_, _, err := RetryQoveryClientApiRequestOnUnauthorized(func(needToRefetchClient bool) (*qovery.ClusterStatus, *http.Response, error) {
		if needToRefetchClient {
			client, errQoveryClient := getQoveryClient()
			if errQoveryClient != nil {
				return nil, nil, errQoveryClient
			}
			*qoveryClient = client
		}
		return (*qoveryClient).ClustersAPI.UpgradeCluster(context.Background(), clusterId).Execute()
	})
	return err
}

// splitClustersAlreadyOnVersion keeps aside clusters already on targetVersion or newer:
// the upgrade endpoint refuses them, and the batch would report an error for each.
func splitClustersAlreadyOnVersion(clusters []ClusterDetails, targetVersion string) (toUpgrade []ClusterDetails, alreadyOnVersion []ClusterDetails) {
	for _, cluster := range clusters {
		if isRunningVersionOrNewer(cluster.ClusterK8sVersion, targetVersion) {
			alreadyOnVersion = append(alreadyOnVersion, cluster)
		} else {
			toUpgrade = append(toUpgrade, cluster)
		}
	}
	return toUpgrade, alreadyOnVersion
}

// isRunningVersionOrNewer compares major.minor only; an unparsable version is never skipped.
func isRunningVersionOrNewer(currentVersion string, targetVersion string) bool {
	currentMajor, currentMinor, okCurrent := parseMajorMinor(currentVersion)
	targetMajor, targetMinor, okTarget := parseMajorMinor(targetVersion)
	if !okCurrent || !okTarget {
		return false
	}
	if currentMajor != targetMajor {
		return currentMajor > targetMajor
	}
	return currentMinor >= targetMinor
}

func parseMajorMinor(version string) (int, int, bool) {
	parts := strings.SplitN(strings.TrimPrefix(strings.TrimSpace(version), "v"), ".", 3)
	if len(parts) < 2 {
		return 0, 0, false
	}
	if !isUnsignedNumber(parts[0]) || !isUnsignedNumber(parts[1]) {
		return 0, 0, false
	}
	major, errMajor := strconv.Atoi(parts[0])
	minor, errMinor := strconv.Atoi(parts[1])
	if errMajor != nil || errMinor != nil {
		return 0, 0, false
	}
	return major, minor, true
}

// isUnsignedNumber rejects the sign strconv.Atoi accepts: "-1.36" must not parse
func isUnsignedNumber(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
