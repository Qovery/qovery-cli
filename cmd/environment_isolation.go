package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/qovery/qovery-cli/utils"
	"github.com/qovery/qovery-client-go"
	"github.com/spf13/cobra"
)

// networkIsolationStatus reads state and reason as plain strings, so a value newer than this CLI still prints.
type networkIsolationStatus struct {
	Isolated bool    `json:"isolated"`
	State    string  `json:"state"`
	Reason   *string `json:"reason"`
}

var errNoNetworkIsolationStatus = errors.New("the API returned no network isolation status")

var networkIsolationStateWords = map[string]string{
	"APPLIED":          "applied",
	"PENDING_REDEPLOY": "waiting for a redeploy",
	"NOT_APPLIED":      "not applied",
	"UNKNOWN":          "unknown",
}

var networkIsolationReasonSentences = map[string]string{
	"BASE_POLICY_ONLY":       "the environment's rules are applied, not the cluster's allowed namespaces and address ranges (catalog-managed cluster)",
	"ISOLATION_OFF":          "isolation is off and nothing is left to remove",
	"KILL_SWITCH_ON":         "the cluster's kill switch network.isolation.disable_all_policies is on",
	"CLUSTER_NOT_SUPPORTED":  "this cluster's kind doesn't support network isolation",
	"ARGOCD_DISCOVERED":      "the environment has apps discovered by ArgoCD, which isolation can't reach",
	"NEVER_DEPLOYED":         "the environment was never deployed: deploy it to apply isolation",
	"SETTINGS_CHANGED":       "the settings changed since the last deploy or restart: redeploy the environment to apply them",
	"LAST_DEPLOYMENT_FAILED": "the last deploy or restart failed: redeploy the environment to apply isolation",
	"ENGINE_OUTDATED":        "the last deploy ran on an engine that doesn't apply isolation: update the engine, then redeploy (the deployment log says how)",
	"ENGINE_VERSION_UNKNOWN": "Qovery can't compare the engine version of the last deploy: redeploy the environment once its cluster runs a released engine version",
}

var environmentIsolationCmd = &cobra.Command{
	Use:   "isolation",
	Short: "Show whether network isolation is applied to an environment",
	Args:  cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		utils.Capture(cmd)

		tokenType, token, err := utils.GetAccessToken(false)
		if err != nil {
			utils.PrintlnErrorToStderr(err)
			os.Exit(1)
		}

		client := utils.GetQoveryClient(tokenType, token)
		_, projectId, err := getOrganizationProjectContextResourcesIds(client)
		if err != nil {
			utils.PrintlnErrorToStderr(err)
			os.Exit(1)
		}

		environments, _, err := client.EnvironmentsAPI.ListEnvironment(context.Background(), projectId).Execute()
		if err != nil {
			utils.PrintlnErrorToStderr(err)
			os.Exit(1)
		}

		env := utils.FindByEnvironmentName(environments.GetResults(), environmentName)
		if env == nil {
			utils.PrintlnErrorToStderr(fmt.Errorf("environment %s not found", environmentName))
			utils.PrintlnInfoToStderr("You can list all environments with: qovery environment list")
			os.Exit(1)
		}

		status, err := getNetworkIsolationStatus(client, env.Id)
		if err != nil {
			utils.PrintlnErrorToStderr(utils.WithAPIErrorDetail(err))
			os.Exit(1)
		}

		if jsonFlag {
			j, err := json.Marshal(status)
			if err != nil {
				utils.PrintlnErrorToStderr(err)
				os.Exit(1)
			}
			utils.Println(string(j))
			return
		}

		utils.Println(renderNetworkIsolationStatus(status))
	},
}

func getNetworkIsolationStatus(client *qovery.APIClient, environmentId string) (networkIsolationStatus, error) {
	_, res, err := client.EnvironmentMainCallsAPI.GetEnvironmentNetworkIsolationStatus(context.Background(), environmentId).Execute()
	if err != nil {
		// A 200 the generated client refused (a state or reason it doesn't know) still goes through the lenient decode.
		var openAPIError *qovery.GenericOpenAPIError
		if res == nil || res.StatusCode != http.StatusOK || !errors.As(err, &openAPIError) {
			return networkIsolationStatus{}, err
		}
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return networkIsolationStatus{}, err
	}
	return decodeNetworkIsolationStatus(body)
}

// decodeNetworkIsolationStatus takes only a JSON object with a non-null isolated and state, keys matched exactly.
func decodeNetworkIsolationStatus(body []byte) (networkIsolationStatus, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil || fields == nil {
		return networkIsolationStatus{}, errNoNetworkIsolationStatus
	}
	var isolated *bool
	var state *string
	if json.Unmarshal(fields["isolated"], &isolated) != nil || isolated == nil ||
		json.Unmarshal(fields["state"], &state) != nil || state == nil {
		return networkIsolationStatus{}, errNoNetworkIsolationStatus
	}
	status := networkIsolationStatus{Isolated: *isolated, State: *state}
	if reason, given := fields["reason"]; given && json.Unmarshal(reason, &status.Reason) != nil {
		return networkIsolationStatus{}, errNoNetworkIsolationStatus
	}
	return status, nil
}

func renderNetworkIsolationStatus(status networkIsolationStatus) string {
	isolation := "off"
	if status.Isolated {
		isolation = "on"
	}

	state, known := networkIsolationStateWords[status.State]
	if !known {
		state = "this CLI version doesn't know this state: run qovery upgrade"
	}

	why := "no reason given."
	if status.Reason == nil && status.State == "APPLIED" {
		why = "the last deploy or restart applied every rule."
	}
	if status.Reason != nil {
		sentence, known := networkIsolationReasonSentences[*status.Reason]
		if !known {
			sentence = "this CLI version doesn't know this reason: run qovery upgrade"
		}
		why = fmt.Sprintf("%s (%s)", sentence, *status.Reason)
	}

	return strings.Join([]string{
		"Network isolation: " + isolation,
		fmt.Sprintf("Status: %s (%s)", state, status.State),
		"Why: " + why,
	}, "\n")
}

func init() {
	environmentCmd.AddCommand(environmentIsolationCmd)
	environmentIsolationCmd.Flags().StringVarP(&organizationName, "organization", "o", "", "Organization Name")
	environmentIsolationCmd.Flags().StringVarP(&projectName, "project", "p", "", "Project Name")
	environmentIsolationCmd.Flags().StringVarP(&environmentName, "environment", "e", "", "Environment Name")
	environmentIsolationCmd.Flags().BoolVarP(&jsonFlag, "json", "", false, "JSON output")
}
