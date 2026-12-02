package cmd

import (
	"context"
	"fmt"
	"github.com/pterm/pterm"
	"github.com/qovery/qovery-cli/utils"
	"github.com/qovery/qovery-client-go"
	"github.com/spf13/cobra"
)

var applicationRedeployCmd = &cobra.Command{
	Use:   "redeploy",
	Short: "Redeploy an application",
	Run: func(cmd *cobra.Command, args []string) {
		utils.Capture(cmd)

		client := utils.GetQoveryClientPanicInCaseOfError()
		validateApplicationArguments(applicationName, applicationNames)
		envId := getEnvironmentIdFromContextPanicInCaseOfError(client)

		applicationList := buildApplicationListFromApplicationNames(client, envId, applicationName, applicationNames)
		checkError(utils.CheckApplicationsCommitId(applicationList, applicationCommitID, "--commit-id"))
		watch := utils.NewServicesWatch(client, envId, applicationIds(applicationList), watchFlag)
		application := applicationList[0]

		var commitId string
		switch {
		case utils.IsLatestCommitKeyword(applicationCommitID):
			latestCommitId, err := utils.ResolveLatestApplicationCommit(client, application.Id, application.Name)
			checkError(err)
			commitId = latestCommitId
		case applicationCommitID != "":
			commitId = applicationCommitID
		default:
			commitId = application.GitRepository.GetDeployedCommitId()
		}

		_, _, err := client.ApplicationActionsAPI.DeployApplication(context.Background(), application.Id).
			DeployRequest(qovery.DeployRequest{GitCommitId: &commitId}).
			Execute()
		checkError(err)
		utils.Println(fmt.Sprintf("Request to redeploy application(s) %s has been queued..", pterm.FgBlue.Sprintf("%s%s", applicationName, applicationNames)))
		watch.Wait(qovery.STATEENUM_DEPLOYED)
	},
}

func init() {
	applicationCmd.AddCommand(applicationRedeployCmd)
	applicationRedeployCmd.Flags().StringVarP(&organizationName, "organization", "", "", "Organization Name")
	applicationRedeployCmd.Flags().StringVarP(&projectName, "project", "", "", "Project Name")
	applicationRedeployCmd.Flags().StringVarP(&environmentName, "environment", "", "", "Environment Name")
	applicationRedeployCmd.Flags().StringVarP(&applicationName, "application", "n", "", "Application Name")
	applicationRedeployCmd.Flags().StringVarP(&applicationCommitID, "commit-id", "c", "", "Application Commit ID, or 'latest' for the newest commit of the branch")
	applicationRedeployCmd.Flags().BoolVarP(&watchFlag, "watch", "w", false, "Watch application status until it's ready or an error occurs")

	_ = applicationRedeployCmd.MarkFlagRequired("application")
}
