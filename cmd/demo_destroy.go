package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/qovery/qovery-cli/utils"
	qovery "github.com/qovery/qovery-client-go"
	"github.com/spf13/cobra"
)

var (
	demoDestroyClusterName        string
	demoDestroyDeleteQoveryConfig bool
	demoDestroyKubeContext        string
	demoDestroyKubeconfig         string
	demoDestroyOrganizationID     string
)

var demoDestroyCmd = &cobra.Command{
	Use:   "destroy",
	Short: "Remove the local demo cluster",
	Args:  cobra.NoArgs,
	Run:   runDemoDestroyCommand,
}

// runDemoDestroyCommand runs `qovery demo destroy` and `qovery admin demo destroy`.
func runDemoDestroyCommand(cmd *cobra.Command, _ []string) {
	utils.Capture(cmd)
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop)
	err := runDemoDestroy(ctx, cmd)
	stop()
	if err != nil {
		utils.CaptureWithEvent(cmd, utils.EndOfExecutionErrorEventName)
		utils.PrintlnError(err)
		os.Exit(1)
	}
	utils.CaptureWithEvent(cmd, utils.EndOfExecutionEventName)
}

func runDemoDestroy(ctx context.Context, cmd *cobra.Command) error {
	if runtime.GOOS == "windows" {
		return errors.New("qovery demo is not supported directly on Windows; use WSL")
	}
	if err := validateDemoClusterName(demoDestroyClusterName); err != nil {
		return err
	}
	if err := validateDemoKubeTarget(demoDestroyKubeContext, demoDestroyKubeconfig); err != nil {
		return err
	}

	var api demoDestroyAPI
	organizationID := ""
	if demoDestroyDeleteQoveryConfig || demoDestroyKubeContext != "" {
		tokenType, token, err := utils.GetAccessToken(false)
		if err != nil {
			return fmt.Errorf("authentication failed; run `qovery auth` first: %w", err)
		}
		organization, _, err := resolveDemoOrganization(demoDestroyOrganizationID, demoDestroyKubeContext != "")
		if err != nil {
			return err
		}
		organizationID = string(organization)
		api = &demoQoveryAPI{client: utils.GetQoveryClient(tokenType, token)}
	}

	orchestrator := demoDestroyOrchestrator{
		api:   api,
		local: newDemoLocalCommands(&demoExecRunner{out: cmd.OutOrStdout()}, "", demoDestroyClusterName, demoDestroyKubeContext, demoDestroyKubeconfig),
		out:   cmd.OutOrStdout(),
	}
	return orchestrator.Destroy(ctx, demoDestroyConfig{
		OrganizationID:     organizationID,
		ClusterName:        demoDestroyClusterName,
		DeleteQoveryConfig: demoDestroyDeleteQoveryConfig,
		KubeContext:        demoDestroyKubeContext,
	})
}

func init() {
	demoDestroyClusterName = "local-demo-" + demoSafeUsername()
	demoDestroyCmd.Flags().StringVarP(&demoDestroyClusterName, "cluster-name", "c", demoDestroyClusterName, "The name of the local demo cluster")
	demoDestroyCmd.Flags().BoolVarP(
		&demoDestroyDeleteQoveryConfig,
		"delete-qovery-config",
		"d",
		false,
		"Also delete the Qovery cluster, its environments, and its Operator association",
	)
	demoCmd.AddCommand(demoDestroyCmd)
}

type demoDestroyAPI interface {
	FindCluster(context.Context, string, string) (string, bool, error)
	DeleteClusterConfig(context.Context, string, string) error
}

type demoDestroyLocal interface {
	CheckDestroyDependencies(context.Context) error
	DeleteK3dCluster(context.Context, string) error
	TeardownLoopback(context.Context) error
	HasOperatorRelease(context.Context) (bool, error)
	UninstallOperator(context.Context) (bool, error)
}

type demoDestroyConfig struct {
	OrganizationID     string
	ClusterName        string
	DeleteQoveryConfig bool
	// KubeContext is set for an Operator installed with `demo up --kube-context`: the kube cluster is kept.
	KubeContext string
}

type demoDestroyOrchestrator struct {
	api   demoDestroyAPI
	local demoDestroyLocal
	out   io.Writer
}

func (o *demoDestroyOrchestrator) Destroy(ctx context.Context, cfg demoDestroyConfig) error {
	o.phase("Checking local dependencies")
	if err := o.local.CheckDestroyDependencies(ctx); err != nil {
		return fmt.Errorf("local dependency check failed: %w", err)
	}

	if cfg.KubeContext != "" {
		return o.destroyFromKubeContext(ctx, cfg)
	}

	clusterID, found := "", false
	var lookupErr error
	if cfg.DeleteQoveryConfig {
		if o.api == nil {
			return errors.New("qovery API is required to delete the remote configuration")
		}
		clusterID, found, lookupErr = o.api.FindCluster(ctx, cfg.OrganizationID, cfg.ClusterName)
		if errors.Is(lookupErr, errNotADemoCluster) {
			return lookupErr
		}
	}

	o.phase("Deleting the local k3d cluster and registry")
	if err := o.local.DeleteK3dCluster(ctx, cfg.ClusterName); err != nil {
		return fmt.Errorf("cannot delete local k3d resources: %w", err)
	}
	if err := o.local.TeardownLoopback(ctx); err != nil {
		_, _ = fmt.Fprintf(o.out, "Warning: cannot remove the local loopback address %s: %v\n", demoNodeIP, err)
	}

	if !cfg.DeleteQoveryConfig {
		_, _ = fmt.Fprintf(o.out, "Local demo cluster %q was deleted. Its Qovery configuration and Operator association were preserved.\n", cfg.ClusterName)
		return nil
	}

	o.phase("Deleting the Qovery cluster configuration")
	if lookupErr != nil {
		return fmt.Errorf("local demo cluster %q was deleted, but its Qovery cluster cannot be looked up; run the command again to delete it: %w", cfg.ClusterName, lookupErr)
	}
	if !found {
		_, _ = fmt.Fprintf(o.out, "Local demo cluster %q was deleted. No Qovery cluster with this name exists in the current organization.\n", cfg.ClusterName)
		return nil
	}
	if err := o.api.DeleteClusterConfig(ctx, cfg.OrganizationID, clusterID); err != nil {
		return fmt.Errorf("cannot delete Qovery cluster configuration: %w", err)
	}
	_, _ = fmt.Fprintf(o.out, "Demo cluster %q and its Qovery configuration were deleted.\n", cfg.ClusterName)
	return nil
}

// destroyFromKubeContext refuses to touch the Operator unless the Qovery cluster named by --cluster-name is a demo
// cluster, or is gone: a production cluster's Operator must not be removed by a mistyped name.
func (o *demoDestroyOrchestrator) destroyFromKubeContext(ctx context.Context, cfg demoDestroyConfig) error {
	if o.api == nil {
		return errors.New("qovery API is required to check the Qovery cluster before uninstalling the Qovery Operator")
	}
	clusterID, found, err := o.api.FindCluster(ctx, cfg.OrganizationID, cfg.ClusterName)
	if errors.Is(err, errNotADemoCluster) {
		return err
	}
	if err != nil {
		return fmt.Errorf("cannot look up the Qovery cluster %q, so the Qovery Operator was not uninstalled: %w", cfg.ClusterName, err)
	}

	o.phase(fmt.Sprintf("Uninstalling the Qovery Operator from kube context %q", cfg.KubeContext))
	var removed bool
	if found {
		removed, err = o.local.UninstallOperator(ctx)
		if err != nil {
			return fmt.Errorf("cannot uninstall the Qovery Operator: %w", err)
		}
	} else {
		// Without the Qovery cluster, nothing ties the releases of this context to the demo: keep them.
		exists, err := o.local.HasOperatorRelease(ctx)
		if err != nil {
			return fmt.Errorf("cannot uninstall the Qovery Operator: %w", err)
		}
		if exists {
			return fmt.Errorf("no Qovery cluster %q exists in the current organization, so the Qovery Operator of kube context %q may belong to another cluster and was not uninstalled; if no cluster uses it, remove it with `helm uninstall` in that kube context", cfg.ClusterName, cfg.KubeContext)
		}
	}
	if removed {
		_, _ = fmt.Fprintf(o.out, "The Qovery Operator was removed from kube context %q.\n", cfg.KubeContext)
	} else {
		_, _ = fmt.Fprintf(o.out, "No Qovery Operator release was found in kube context %q.\n", cfg.KubeContext)
	}

	if !cfg.DeleteQoveryConfig {
		_, _ = fmt.Fprintf(o.out, "Kube context %q was kept. The Qovery configuration of cluster %q was preserved.\n", cfg.KubeContext, cfg.ClusterName)
		return nil
	}

	o.phase("Deleting the Qovery cluster configuration")
	if !found {
		_, _ = fmt.Fprintf(o.out, "Kube context %q was kept. No Qovery cluster with this name exists in the current organization.\n", cfg.KubeContext)
		return nil
	}
	if err := o.api.DeleteClusterConfig(ctx, cfg.OrganizationID, clusterID); err != nil {
		return fmt.Errorf("cannot delete Qovery cluster configuration: %w", err)
	}
	_, _ = fmt.Fprintf(o.out, "The Qovery configuration of cluster %q was deleted. Kube context %q was kept.\n", cfg.ClusterName, cfg.KubeContext)
	return nil
}

func (o *demoDestroyOrchestrator) phase(message string) {
	_, _ = fmt.Fprintf(o.out, "\n==> %s\n", message)
}

func (a *demoQoveryAPI) DeleteClusterConfig(ctx context.Context, organizationID string, clusterID string) error {
	_, err := callDemoAPIWithoutBody(a, func(client *qovery.APIClient) (*http.Response, error) {
		return client.ClustersAPI.DeleteCluster(ctx, organizationID, clusterID).
			DeleteMode(qovery.CLUSTERDELETEMODE_DELETE_QOVERY_CONFIG).
			Execute()
	})
	return err
}

func (l *demoLocalCommands) CheckDestroyDependencies(_ context.Context) error {
	dependencies := []string{"docker", "k3d"}
	if l.existingCluster {
		dependencies = []string{"helm"}
	}
	for _, dependency := range dependencies {
		if err := l.runner.LookPath(dependency); err != nil {
			return fmt.Errorf("required command %q is not installed", dependency)
		}
	}
	return nil
}

// UninstallOperator removes every release of the qovery-operator chart from the kube context. It reports false
// when there was none, so a second run succeeds.
func (l *demoLocalCommands) UninstallOperator(ctx context.Context) (bool, error) {
	releases, err := l.listAllHelmReleases(ctx)
	if err != nil {
		return false, err
	}
	removed := false
	for _, release := range releases {
		if !isDemoOperatorChart(release.Chart) {
			continue
		}
		args := append([]string{"uninstall", release.Name, "--namespace", release.Namespace}, l.helmTarget()...)
		args = append(args, "--wait", "--timeout", "10m")
		if _, err := l.runner.Run(ctx, "helm", args...); err != nil {
			return false, commandFailed("helm uninstall", err)
		}
		removed = true
	}
	return removed, nil
}

func (l *demoLocalCommands) HasOperatorRelease(ctx context.Context) (bool, error) {
	releases, err := l.listAllHelmReleases(ctx)
	if err != nil {
		return false, err
	}
	for _, release := range releases {
		if isDemoOperatorChart(release.Chart) {
			return true, nil
		}
	}
	return false, nil
}

// isDemoOperatorChart tells whether a `helm list` chart field (`<name>-<version>`) is the Operator chart, and not
// another chart whose name starts the same way, such as qovery-operator-exporter.
func isDemoOperatorChart(chart string) bool {
	version, found := strings.CutPrefix(chart, demoOperatorComponentKey+"-")
	if !found {
		return false
	}
	version = strings.TrimPrefix(version, "v")
	digits := len(version) - len(strings.TrimLeft(version, "0123456789"))
	return digits > 0 && digits < len(version) && version[digits] == '.'
}

// demoHelmListPageSize is the default of `helm list --max`; `--max 0` returns a server default, not every release.
const demoHelmListPageSize = 256

type demoHelmRelease struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Chart     string `json:"chart"`
}

// listAllHelmReleases pages through `helm list` so a release past the first page is not missed.
func (l *demoLocalCommands) listAllHelmReleases(ctx context.Context) ([]demoHelmRelease, error) {
	var all []demoHelmRelease
	for {
		args := append([]string{"list"}, l.helmTarget()...)
		args = append(args, "--all-namespaces", "--deployed", "--failed", "--pending", "--superseded", "--uninstalling",
			"--max", strconv.Itoa(demoHelmListPageSize), "--offset", strconv.Itoa(len(all)), "--output", "json")
		output, err := l.runner.RunQuietStdout(ctx, "helm", args...)
		if err != nil {
			return nil, commandFailed("helm list", err)
		}
		var page []demoHelmRelease
		if err := json.Unmarshal(output, &page); err != nil {
			return nil, errors.New("helm returned an invalid release list")
		}
		all = append(all, page...)
		if len(page) < demoHelmListPageSize {
			return all, nil
		}
	}
}

func (l *demoLocalCommands) DeleteK3dCluster(ctx context.Context, name string) error {
	output, err := l.runner.RunUnlogged(ctx, "k3d", "cluster", "list", "--output", "json")
	if err != nil {
		return commandFailed("k3d cluster list", err)
	}
	var clusters []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(output, &clusters); err != nil {
		return errors.New("k3d returned an invalid cluster list")
	}
	registryShared, err := l.demoRegistryUsedOutsideCluster(ctx, name)
	if err != nil {
		return err
	}
	for _, cluster := range clusters {
		if cluster.Name == name {
			if _, err := l.runner.Run(ctx, "k3d", "cluster", "delete", name); err != nil {
				return commandFailed("k3d cluster delete", err)
			}
			break
		}
	}
	if registryShared {
		return nil
	}
	return l.deleteDemoRegistry(ctx)
}

func (l *demoLocalCommands) demoRegistryUsedOutsideCluster(ctx context.Context, clusterName string) (bool, error) {
	containerName, found, err := l.findDemoRegistry(ctx)
	if err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}

	output, err := l.runner.RunQuiet(ctx, "docker", "inspect", containerName)
	if err != nil {
		return false, commandFailed("docker inspect demo registry", err)
	}
	var containers []struct {
		NetworkSettings struct {
			Networks map[string]json.RawMessage `json:"Networks"`
		} `json:"NetworkSettings"`
	}
	if err := json.Unmarshal(output, &containers); err != nil || len(containers) != 1 {
		return false, errors.New("docker returned invalid demo registry details")
	}
	targetNetwork := "k3d-" + clusterName
	for network := range containers[0].NetworkSettings.Networks {
		if strings.HasPrefix(network, "k3d-") && network != targetNetwork {
			return true, nil
		}
	}
	return false, nil
}

func (l *demoLocalCommands) deleteDemoRegistry(ctx context.Context) error {
	containerName, found, err := l.findDemoRegistry(ctx)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	if _, err := l.runner.Run(ctx, "k3d", "registry", "delete", containerName); err != nil {
		return commandFailed("k3d registry delete", err)
	}
	return nil
}

func (l *demoLocalCommands) TeardownLoopback(ctx context.Context) error {
	if l.goos == "darwin" {
		output, err := l.runner.RunQuiet(ctx, "ifconfig", "lo0")
		if err != nil {
			return commandFailed("macOS loopback inspection", err)
		}
		if !loopbackHasAddress(output, demoNodeIP) {
			return nil
		}
		if _, err := l.runner.Run(ctx, "sudo", "ifconfig", "lo0", "-alias", demoNodeIP); err != nil {
			return commandFailed("macOS loopback removal", err)
		}
		return nil
	}
	if l.goos != "linux" {
		return nil
	}
	version, err := os.ReadFile("/proc/version")
	if err != nil || !strings.Contains(strings.ToLower(string(version)), "microsoft") {
		return nil
	}
	output, err := l.runner.RunQuiet(ctx, "ip", "addr", "show", "dev", "lo")
	if err != nil {
		return commandFailed("WSL loopback inspection", err)
	}
	if loopbackHasAddress(output, demoNodeIP) {
		if _, err := l.runner.Run(ctx, "sudo", "ip", "addr", "del", demoNodeIP+"/32", "dev", "lo"); err != nil {
			return commandFailed("WSL loopback removal", err)
		}
	}
	powershell := "powershell.exe"
	if err := l.runner.LookPath(powershell); err != nil {
		powershell = "/mnt/c/Windows/System32/WindowsPowerShell/v1.0/powershell.exe"
	}
	command := fmt.Sprintf("Start-Process netsh -Verb RunAs -Wait -ArgumentList \"interface ipv4 delete address name='Loopback Pseudo-Interface 1' address=%s\"", demoNodeIP)
	if _, err := l.runner.Run(ctx, powershell, "-NoProfile", "-Command", command); err != nil {
		return commandFailed("Windows loopback removal", err)
	}
	return nil
}
