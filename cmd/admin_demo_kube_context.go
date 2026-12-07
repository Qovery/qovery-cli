package cmd

import (
	"errors"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/qovery/qovery-cli/utils"
)

// The existing kube context mode is for the Qovery team (qovery-local-stack). It lives under the hidden admin
// command so that the public `qovery demo up` and `qovery demo destroy` keep their flags and behavior.
var (
	adminDemoUpCmd = &cobra.Command{
		Use:   "up",
		Short: "Install the Qovery Operator into an existing kube context, without prompting",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			requireDemoKubeContext(demoTargetKubeContext)
			runDemoUpCommand(cmd, args)
		},
	}
	adminDemoDestroyCmd = &cobra.Command{
		Use:   "destroy",
		Short: "Remove the Qovery Operator from an existing kube context, and keep the kube cluster",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			requireDemoKubeContext(demoDestroyKubeContext)
			runDemoDestroyCommand(cmd, args)
		},
	}
)

// requireDemoKubeContext exits when --kube-context is empty: the shared flow would fall back to a local k3d cluster.
func requireDemoKubeContext(kubeContext string) {
	if err := validateAdminDemoKubeContext(kubeContext); err != nil {
		utils.PrintlnError(err)
		os.Exit(1)
	}
}

func validateAdminDemoKubeContext(kubeContext string) error {
	if strings.TrimSpace(kubeContext) == "" {
		return errors.New("--kube-context must not be empty")
	}
	return nil
}

func init() {
	clusterName := "local-demo-" + demoSafeUsername()

	adminDemoUpCmd.Flags().StringVarP(&demoClusterName, "cluster-name", "c", clusterName, "The name of the Qovery cluster to create or reuse")
	adminDemoUpCmd.Flags().BoolVar(&demoDebug, "debug", false, "Enable debug mode")
	adminDemoUpCmd.Flags().StringVar(&demoTargetKubeContext, "kube-context", "", "The kube context to install the Qovery Operator into")
	adminDemoUpCmd.Flags().StringVar(&demoKubeconfig, "kubeconfig", "", "The kubeconfig file holding --kube-context (default: the kubectl and helm default)")
	adminDemoUpCmd.Flags().StringVar(&demoOrganizationID, "organization-id", "", "The organization ID (default: the current context organization)")
	adminDemoUpCmd.Flags().BoolVar(&demoSkipCatalog, "skip-catalog", false, "Do not deploy the platform catalog once the Qovery Operator is connected")
	_ = adminDemoUpCmd.MarkFlagRequired("kube-context")
	adminDemoCmd.AddCommand(adminDemoUpCmd)

	adminDemoDestroyCmd.Flags().StringVarP(&demoDestroyClusterName, "cluster-name", "c", clusterName, "The name of the Qovery cluster")
	adminDemoDestroyCmd.Flags().BoolVarP(
		&demoDestroyDeleteQoveryConfig,
		"delete-qovery-config",
		"d",
		false,
		"Also delete the Qovery cluster, its environments, and its Operator association",
	)
	adminDemoDestroyCmd.Flags().StringVar(&demoDestroyKubeContext, "kube-context", "", "The kube context to remove the Qovery Operator from")
	adminDemoDestroyCmd.Flags().StringVar(&demoDestroyKubeconfig, "kubeconfig", "", "The kubeconfig file holding --kube-context (default: the kubectl and helm default)")
	adminDemoDestroyCmd.Flags().StringVar(&demoDestroyOrganizationID, "organization-id", "", "The organization ID (default: the current context organization)")
	_ = adminDemoDestroyCmd.MarkFlagRequired("kube-context")
	adminDemoCmd.AddCommand(adminDemoDestroyCmd)
}
