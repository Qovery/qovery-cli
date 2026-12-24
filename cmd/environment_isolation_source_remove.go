package cmd

import (
	"github.com/qovery/qovery-cli/utils"
	"github.com/spf13/cobra"
)

var environmentIsolationSourceRemoveCmd = &cobra.Command{
	Use:   "remove",
	Short: "Remove allowed traffic sources from an environment",
	Long:  sourceEditLongHelp,
	Args:  cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		utils.Capture(cmd)

		exitOnSourceError(runSourceEdit(false))
	},
}

func init() {
	environmentIsolationSourceCmd.AddCommand(environmentIsolationSourceRemoveCmd)
	registerSourceEditFlags(environmentIsolationSourceRemoveCmd)
}
