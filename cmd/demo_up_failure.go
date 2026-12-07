package cmd

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const (
	demoErrorUnsupportedOS            = "UNSUPPORTED_OS"
	demoErrorAuthentication           = "AUTHENTICATION_FAILED"
	demoErrorOrganization             = "ORGANIZATION_NOT_RESOLVED"
	demoErrorInvalidClusterName       = "INVALID_CLUSTER_NAME"
	demoErrorInvalidKubeTarget        = "INVALID_KUBE_TARGET"
	demoErrorMissingDependency        = "MISSING_DEPENDENCY"
	demoErrorDockerNotRunning         = "DOCKER_NOT_RUNNING"
	demoErrorQoveryAPI                = "QOVERY_API_ERROR"
	demoErrorClusterNameNotADemo      = "CLUSTER_NAME_NOT_A_DEMO"
	demoErrorK3dCluster               = "K3D_CLUSTER_FAILED"
	demoErrorSubnetInUse              = "DEMO_SUBNET_IN_USE"
	demoErrorLoopback                 = "LOOPBACK_SETUP_FAILED"
	demoErrorDockerDiskPressure       = "DOCKER_DISK_PRESSURE"
	demoErrorHelmList                 = "HELM_LIST_FAILED"
	demoErrorLegacyRelease            = "LEGACY_RELEASE_EXISTS"
	demoErrorOperatorInstall          = "OPERATOR_INSTALL_FAILED"
	demoErrorOperatorHeartbeatTimeout = "OPERATOR_HEARTBEAT_TIMEOUT"
	demoErrorClusterDeployment        = "CLUSTER_DEPLOYMENT_FAILED"
	demoErrorClusterDeploymentTimeout = "CLUSTER_DEPLOYMENT_TIMEOUT"
	demoErrorWorkloadVerification     = "WORKLOAD_VERIFICATION_FAILED"
)

const (
	demoAPIOperationListOnPremiseCredentials   = "list_on_premise_credentials"
	demoAPIOperationCreateOnPremiseCredentials = "create_on_premise_credentials"
	demoAPIOperationFindCluster                = "find_cluster"
	demoAPIOperationCreateCluster              = "create_cluster"
	demoAPIOperationConfigureOperator          = "configure_operator"
	demoAPIOperationOperatorBootstrap          = "operator_bootstrap"
	demoAPIOperationAttachOperator             = "attach_operator"
	demoAPIOperationOperatorStatus             = "operator_status"
	demoAPIOperationClusterStatus              = "cluster_status"
	demoAPIOperationDeployCluster              = "deploy_cluster"
)

type demoFailure struct {
	code         string
	safeMessage  string
	err          error
	apiOperation string
}

func (f *demoFailure) Error() string { return f.err.Error() }

func (f *demoFailure) Unwrap() error { return f.err }

func newDemoFailure(code string, safeMessage string, err error) error {
	return &demoFailure{code: code, safeMessage: safeMessage, err: err}
}

type demoAPIError struct {
	statusCode int
	err        error
}

func (e *demoAPIError) Error() string { return e.err.Error() }

func (e *demoAPIError) Unwrap() error { return e.err }

func demoHTTPStatus(err error) int {
	var apiErr *demoAPIError
	if errors.As(err, &apiErr) {
		return apiErr.statusCode
	}
	return 0
}

func demoRedactedAPIError(err error, message string) error {
	return &demoAPIError{statusCode: demoHTTPStatus(err), err: errors.New(message)}
}

func demoQoveryAPIFailure(operation string, err error) error {
	return &demoFailure{code: demoErrorQoveryAPI, safeMessage: "A Qovery API request failed.", err: err, apiOperation: operation}
}

func demoOrganizationAccessFailure(cfg demoConfig, operation string, err error) error {
	if demoHTTPStatus(err) != http.StatusForbidden {
		return demoQoveryAPIFailure(operation, err)
	}
	if cfg.ExistingKubeContext != "" {
		return demoQoveryAPIFailure(operation, fmt.Errorf(
			"%w\nYour current Qovery login cannot access the organization %s.\nPass another --organization-id, or run `qovery auth` to log in with another account, then run `qovery admin demo up` again.\nOrganization in the Console: %s",
			err, demoOrganizationLabel(cfg), demoOrganizationConsoleURL(cfg.OrganizationID),
		))
	}
	return demoQoveryAPIFailure(operation, fmt.Errorf(
		"%w\nYour CLI context points to the organization %s, which your current Qovery login cannot access.\nRun `qovery context set` to pick another organization, or `qovery auth` to log in with another account, then run `qovery demo up` again.\nOrganization in the Console: %s",
		err, demoOrganizationLabel(cfg), demoOrganizationConsoleURL(cfg.OrganizationID),
	))
}

func demoCredentialsCreationFailure(cfg demoConfig, err error) error {
	if demoHTTPStatus(err) != http.StatusForbidden {
		return demoQoveryAPIFailure(demoAPIOperationCreateOnPremiseCredentials, err)
	}
	if cfg.ExistingKubeContext != "" {
		return demoQoveryAPIFailure(demoAPIOperationCreateOnPremiseCredentials, fmt.Errorf(
			"%w\nThe organization %s has no On-Premise credentials yet, and your account is not allowed to create them: it needs the permission to manage infrastructure.\nAsk an organization admin to run `qovery admin demo up` once, or pass the --organization-id of an organization you administer.\nOrganization in the Console: %s",
			err, demoOrganizationLabel(cfg), demoOrganizationConsoleURL(cfg.OrganizationID),
		))
	}
	return demoQoveryAPIFailure(demoAPIOperationCreateOnPremiseCredentials, fmt.Errorf(
		"%w\nThe organization %s has no On-Premise credentials yet, and your account is not allowed to create them: it needs the permission to manage infrastructure.\nAsk an organization admin to run `qovery demo up` once, or run `qovery context set` to pick an organization you administer.\nOrganization in the Console: %s",
		err, demoOrganizationLabel(cfg), demoOrganizationConsoleURL(cfg.OrganizationID),
	))
}

func demoOrganizationLabel(cfg demoConfig) string {
	if cfg.OrganizationName == "" {
		return cfg.OrganizationID
	}
	return fmt.Sprintf("%q (%s)", cfg.OrganizationName, cfg.OrganizationID)
}

func demoOrganizationConsoleURL(organizationID string) string {
	return fmt.Sprintf("https://console.qovery.com/organization/%s", organizationID)
}

func demoFailureDetails(err error) (string, string) {
	var failure *demoFailure
	if errors.As(err, &failure) {
		return failure.code, failure.safeMessage
	}
	return demoUnknownErrorCode, demoSafeErrorMessage
}

func demoFailureAPIDetails(err error) (string, int) {
	var failure *demoFailure
	if errors.As(err, &failure) && failure.apiOperation != "" {
		return failure.apiOperation, demoHTTPStatus(err)
	}
	return "", 0
}

func demoDockerDiskPressureError(nodeName string, waited time.Duration) error {
	return newDemoFailure(
		demoErrorDockerDiskPressure,
		"Docker is running out of disk space: Kubernetes cannot start new pods.",
		fmt.Errorf("node %s of the local cluster is still under disk pressure (%s) after %s: Docker is running out of disk space. Free space with `docker builder prune -f` and `docker image prune -a -f`, or increase the disk size in Docker Desktop (Settings > Resources), then run `qovery demo up` again", nodeName, demoDiskPressureTaint, waited),
	)
}

func demoSubnetInUseError(networkName string) error {
	hint := fmt.Sprintf("Remove this network with `docker network rm %s`, then run `qovery demo up` again.", demoShellQuote(networkName))
	if clusterName, isK3d := strings.CutPrefix(networkName, "k3d-"); isK3d {
		hint = fmt.Sprintf(
			"k3d created it for the cluster %q. If it is an old demo cluster, delete it with `k3d cluster delete %s`. If that cluster no longer exists, remove the network with `docker network rm %s`. Then run `qovery demo up` again.",
			clusterName, demoShellQuote(clusterName), demoShellQuote(networkName),
		)
	}
	return newDemoFailure(
		demoErrorSubnetInUse,
		fmt.Sprintf("Another Docker network already uses the demo subnet %s.", demoSubnet),
		fmt.Errorf("the Docker network %q already uses the demo subnet %s\n%s", networkName, demoSubnet, hint),
	)
}

var demoShellSafeWord = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

func demoShellQuote(word string) string {
	if demoShellSafeWord.MatchString(word) {
		return word
	}
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}

var demoDependencyInstallDocs = map[string]string{
	"docker":  "https://docs.docker.com/get-started/get-docker/",
	"k3d":     "https://k3d.io/stable/#installation",
	"helm":    "https://helm.sh/docs/intro/install/",
	"kubectl": "https://kubernetes.io/docs/tasks/tools/",
}

func missingDemoDependenciesError(goos string, missing []string) error {
	var message strings.Builder
	fmt.Fprintf(&message, "required commands are not installed: %s\nInstall them, then run `qovery demo up` again:", strings.Join(missing, ", "))
	var brewInstallable []string
	for _, dependency := range missing {
		if dependency != "docker" {
			brewInstallable = append(brewInstallable, dependency)
		}
	}
	if goos == "darwin" && len(brewInstallable) > 0 {
		fmt.Fprintf(&message, "\n  brew install %s", strings.Join(brewInstallable, " "))
	}
	for _, dependency := range missing {
		fmt.Fprintf(&message, "\n  %s: %s", dependency, demoDependencyInstallDocs[dependency])
	}
	return newDemoFailure(
		demoErrorMissingDependency,
		fmt.Sprintf("Required commands are not installed: %s.", strings.Join(missing, ", ")),
		errors.New(message.String()),
	)
}
