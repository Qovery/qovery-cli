package cmd

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/qovery/qovery-cli/utils"
	"github.com/qovery/qovery-client-go"
	"github.com/spf13/cobra"
)

var environmentIsolated bool

var environmentUpdateCmd = &cobra.Command{
	Use:   "update",
	Short: "Update an environment",
	Args:  cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		utils.Capture(cmd)

		tokenType, token, err := utils.GetAccessToken(false)
		if err != nil {
			utils.PrintlnError(err)
			os.Exit(1)
		}

		client := utils.GetQoveryClient(tokenType, token)
		_, projectId, err := getOrganizationProjectContextResourcesIds(client)

		if err != nil {
			utils.PrintlnError(err)
			os.Exit(1)
		}

		environments, _, err := client.EnvironmentsAPI.ListEnvironment(context.Background(), projectId).Execute()

		if err != nil {
			utils.PrintlnError(err)
			os.Exit(1)
		}

		env := utils.FindByEnvironmentName(environments.GetResults(), environmentName)

		if env == nil {
			utils.PrintlnError(fmt.Errorf("environment %s not found", environmentName))
			utils.PrintlnInfo("You can list all environments with: qovery environment list")
			os.Exit(1)
		}

		var isolated *bool
		if cmd.Flags().Changed("isolated") {
			isolated = &environmentIsolated
		}
		req := environmentEditRequest(env, newEnvironmentName, environmentType, isolated)

		_, _, err = client.EnvironmentMainCallsAPI.EditEnvironment(context.Background(), env.Id).EnvironmentEditRequest(req).Execute()

		if err != nil {
			utils.PrintlnError(utils.WithAPIErrorDetail(err))
			os.Exit(1)
		}

		utils.Println("Environment is updated!")

		if isolated == nil {
			return
		}
		status, err := getNetworkIsolationStatus(client, env.Id)
		if err != nil {
			utils.PrintlnInfo(fmt.Sprintf("Network isolation status unavailable: %s. Check it with: %s", utils.WithAPIErrorDetail(err), environmentIsolationCommand(organizationName, projectName, req.GetName())))
			return
		}
		utils.Println(renderNetworkIsolationStatus(status))
	},
}

// environmentEditRequest always carries name and mode: the API refuses an edit without a name, and
// stores DEVELOPMENT when mode is absent. Without newType, the stored mode is kept, PREVIEW included.
func environmentEditRequest(env *qovery.Environment, newName string, newType string, isolated *bool) qovery.EnvironmentEditRequest {
	name := env.Name
	if newName != "" {
		name = newName
	}
	mode := qovery.CreateEnvironmentModeEnum(env.Mode)
	if newType != "" {
		mode = getEnvironmentType(newType)
	}
	return qovery.EnvironmentEditRequest{
		Name:     &name,
		Mode:     &mode,
		Isolated: isolated,
	}
}

// environmentIsolationCommand keeps the organization and project the user gave, each value quoted for a shell.
func environmentIsolationCommand(organization string, project string, environment string) string {
	command := "qovery environment isolation"
	if organization != "" {
		command += " --organization " + demoShellQuote(organization)
	}
	if project != "" {
		command += " --project " + demoShellQuote(project)
	}
	return command + " -e " + demoShellQuote(environment)
}

func getEnvironmentType(environmentType string) qovery.CreateEnvironmentModeEnum {
	switch strings.ToUpper(environmentType) {
	case "DEVELOPMENT":
		return qovery.CREATEENVIRONMENTMODEENUM_DEVELOPMENT
	case "PRODUCTION":
		return qovery.CREATEENVIRONMENTMODEENUM_PRODUCTION
	case "STAGING":
		return qovery.CREATEENVIRONMENTMODEENUM_STAGING
	}

	return qovery.CREATEENVIRONMENTMODEENUM_DEVELOPMENT
}

func init() {
	environmentCmd.AddCommand(environmentUpdateCmd)
	environmentUpdateCmd.Flags().StringVarP(&organizationName, "organization", "o", "", "Organization Name")
	environmentUpdateCmd.Flags().StringVarP(&projectName, "project", "p", "", "Project Name")
	environmentUpdateCmd.Flags().StringVarP(&environmentName, "environment", "e", "", "Environment Name")
	environmentUpdateCmd.Flags().StringVarP(&newEnvironmentName, "name", "", "", "New Environment Name")
	environmentUpdateCmd.Flags().StringVarP(&environmentType, "type", "", "", "Change Environment Type (DEVELOPMENT|STAGING|PRODUCTION)")
	environmentUpdateCmd.Flags().BoolVar(&environmentIsolated, "isolated", false, "Network isolation of the environment (--isolated=true|false), applied at the next deploy or restart")
}
