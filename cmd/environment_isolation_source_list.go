package cmd

import (
	"github.com/qovery/qovery-cli/utils"
	"github.com/spf13/cobra"
)

var environmentIsolationSourceListCmd = &cobra.Command{
	Use:   "list",
	Short: "List the allowed traffic sources of an environment",
	Args:  cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		utils.Capture(cmd)

		exitOnSourceError(runSourceList())
	},
}

func init() {
	environmentIsolationSourceCmd.AddCommand(environmentIsolationSourceListCmd)
	registerSourceFlags(environmentIsolationSourceListCmd)
}
