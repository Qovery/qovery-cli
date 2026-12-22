package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/qovery/qovery-client-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func reasonPtr(reason string) *string {
	return &reason
}

func TestRenderNetworkIsolationStatusReasons(t *testing.T) {
	reasons := map[string]string{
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
	require.Len(t, reasons, len(qovery.AllowedEnvironmentNetworkIsolationReasonEnumEnumValues))
	for _, reason := range qovery.AllowedEnvironmentNetworkIsolationReasonEnumEnumValues {
		t.Run(string(reason), func(t *testing.T) {
			sentence, ok := reasons[string(reason)]
			require.True(t, ok, "no expected sentence for %s", reason)
			got := renderNetworkIsolationStatus(networkIsolationStatus{Isolated: true, State: "NOT_APPLIED", Reason: reasonPtr(string(reason))})
			assert.Equal(t, "Network isolation: on\nStatus: not applied (NOT_APPLIED)\nWhy: "+sentence+" ("+string(reason)+")", got)
		})
	}
}

func TestRenderNetworkIsolationStatusStates(t *testing.T) {
	states := map[string]string{
		"APPLIED":          "applied",
		"PENDING_REDEPLOY": "waiting for a redeploy",
		"NOT_APPLIED":      "not applied",
		"UNKNOWN":          "unknown",
		"QUARANTINED":      "this CLI version doesn't know this state: run qovery upgrade",
	}
	require.Len(t, qovery.AllowedEnvironmentNetworkIsolationStateEnumEnumValues, len(states)-1)
	for _, state := range qovery.AllowedEnvironmentNetworkIsolationStateEnumEnumValues {
		_, ok := states[string(state)]
		require.True(t, ok, "no expected words for %s", state)
	}
	for state, words := range states {
		t.Run(state, func(t *testing.T) {
			got := renderNetworkIsolationStatus(networkIsolationStatus{Isolated: false, State: state, Reason: reasonPtr("ISOLATION_OFF")})
			assert.Equal(t, "Network isolation: off\nStatus: "+words+" ("+state+")\nWhy: isolation is off and nothing is left to remove (ISOLATION_OFF)", got)
		})
	}
}

func TestRenderNetworkIsolationStatusNullReason(t *testing.T) {
	got := renderNetworkIsolationStatus(networkIsolationStatus{Isolated: true, State: "APPLIED"})
	assert.Equal(t, "Network isolation: on\nStatus: applied (APPLIED)\nWhy: the last deploy or restart applied every rule.", got)
}

func TestRenderNetworkIsolationStatusNullReasonWithoutApplied(t *testing.T) {
	states := map[string]string{
		"PENDING_REDEPLOY": "waiting for a redeploy",
		"NOT_APPLIED":      "not applied",
		"UNKNOWN":          "unknown",
		"QUARANTINED":      "this CLI version doesn't know this state: run qovery upgrade",
	}
	for state, words := range states {
		t.Run(state, func(t *testing.T) {
			got := renderNetworkIsolationStatus(networkIsolationStatus{Isolated: true, State: state})
			assert.Equal(t, "Network isolation: on\nStatus: "+words+" ("+state+")\nWhy: no reason given.", got)
		})
	}
}

func TestRenderNetworkIsolationStatusUnknownReason(t *testing.T) {
	got := renderNetworkIsolationStatus(networkIsolationStatus{Isolated: true, State: "PENDING_REDEPLOY", Reason: reasonPtr("NEW_REASON")})
	assert.Equal(t, "Network isolation: on\nStatus: waiting for a redeploy (PENDING_REDEPLOY)\nWhy: this CLI version doesn't know this reason: run qovery upgrade (NEW_REASON)", got)
}

func networkIsolationStatusFromServer(t *testing.T, code int, body string) (networkIsolationStatus, error) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/environment/env-1/networkIsolationStatus", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	configuration := qovery.NewConfiguration()
	configuration.Servers = qovery.ServerConfigurations{{URL: server.URL}}
	return getNetworkIsolationStatus(qovery.NewAPIClient(configuration), "env-1")
}

func TestGetNetworkIsolationStatusDecodes(t *testing.T) {
	cases := []struct {
		name string
		body string
		want networkIsolationStatus
	}{
		{"known values", `{"isolated":true,"state":"PENDING_REDEPLOY","reason":"SETTINGS_CHANGED"}`, networkIsolationStatus{Isolated: true, State: "PENDING_REDEPLOY", Reason: reasonPtr("SETTINGS_CHANGED")}},
		{"null reason", `{"isolated":true,"state":"APPLIED","reason":null}`, networkIsolationStatus{Isolated: true, State: "APPLIED"}},
		{"unknown reason", `{"isolated":false,"state":"NOT_APPLIED","reason":"NEW_REASON"}`, networkIsolationStatus{Isolated: false, State: "NOT_APPLIED", Reason: reasonPtr("NEW_REASON")}},
		{"unknown state", `{"isolated":true,"state":"QUARANTINED","reason":null}`, networkIsolationStatus{Isolated: true, State: "QUARANTINED"}},
		{"no reason key", `{"isolated":false,"state":"NOT_APPLIED"}`, networkIsolationStatus{Isolated: false, State: "NOT_APPLIED"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := networkIsolationStatusFromServer(t, http.StatusOK, c.body)
			require.NoError(t, err)
			assert.Equal(t, c.want, got)
		})
	}
}

func TestGetNetworkIsolationStatusKeepsAPIErrors(t *testing.T) {
	_, err := networkIsolationStatusFromServer(t, http.StatusNotFound, `{"detail":"environment not found"}`)
	require.Error(t, err)
	assert.Equal(t, "404 Not Found", err.Error())
}

func TestGetNetworkIsolationStatusEmptyNullOrIncompleteBody(t *testing.T) {
	bodies := []string{
		"",
		"null",
		`[true,"APPLIED",null]`,
		"{}",
		`{"state":"APPLIED","reason":null}`,
		`{"isolated":true,"reason":null}`,
		`{"isolated":null,"state":"APPLIED"}`,
		`{"Isolated":true,"State":"APPLIED"}`,
		`{"isolated":"yes","state":"APPLIED","reason":null}`,
		`{"isolated":true,"state":"APPLIED","reason":3}`,
	}
	for _, body := range bodies {
		_, err := networkIsolationStatusFromServer(t, http.StatusOK, body)
		assert.Equal(t, errNoNetworkIsolationStatus, err, "body %q", body)
	}
}

func TestNetworkIsolationStatusJSON(t *testing.T) {
	withReason, err := json.Marshal(networkIsolationStatus{Isolated: false, State: "NOT_APPLIED", Reason: reasonPtr("NEW_REASON")})
	require.NoError(t, err)
	assert.Equal(t, `{"isolated":false,"state":"NOT_APPLIED","reason":"NEW_REASON"}`, string(withReason))

	nullReason, err := json.Marshal(networkIsolationStatus{Isolated: true, State: "APPLIED"})
	require.NoError(t, err)
	assert.Equal(t, `{"isolated":true,"state":"APPLIED","reason":null}`, string(nullReason))
}

func TestEnvironmentIsolationCmdRefusesPositionalArgs(t *testing.T) {
	require.Error(t, environmentIsolationCmd.Args(environmentIsolationCmd, []string{"false"}))
	require.NoError(t, environmentIsolationCmd.Args(environmentIsolationCmd, nil))
}
