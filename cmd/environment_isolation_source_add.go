package cmd

import (
	"github.com/qovery/qovery-cli/utils"
	"github.com/spf13/cobra"
)

var environmentIsolationSourceAddCmd = &cobra.Command{
	Use:   "add",
	Short: "Add allowed traffic sources to an environment",
	Long:  sourceEditLongHelp,
	Args:  cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		utils.Capture(cmd)

		exitOnSourceError(runSourceEdit(true))
	},
}

func init() {
	environmentIsolationSourceCmd.AddCommand(environmentIsolationSourceAddCmd)
	registerSourceEditFlags(environmentIsolationSourceAddCmd)
}
