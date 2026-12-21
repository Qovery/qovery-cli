package cmd

import (
	"encoding/json"
	"testing"

	"github.com/qovery/qovery-client-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func editRequestBody(t *testing.T, req qovery.EnvironmentEditRequest) map[string]interface{} {
	t.Helper()
	raw, err := json.Marshal(req)
	require.NoError(t, err)
	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(raw, &body))
	return body
}

func boolPtr(value bool) *bool {
	return &value
}

func TestEnvironmentEditRequestIsolated(t *testing.T) {
	env := &qovery.Environment{Name: "staging", Mode: qovery.ENVIRONMENTMODEENUM_STAGING}

	without := editRequestBody(t, environmentEditRequest(env, "", "", nil))
	assert.NotContains(t, without, "isolated")

	off := editRequestBody(t, environmentEditRequest(env, "", "", boolPtr(false)))
	assert.Equal(t, false, off["isolated"])

	on := editRequestBody(t, environmentEditRequest(env, "", "", boolPtr(true)))
	assert.Equal(t, true, on["isolated"])
}

func TestEnvironmentEditRequestKeepsStoredMode(t *testing.T) {
	modes := []qovery.EnvironmentModeEnum{
		qovery.ENVIRONMENTMODEENUM_DEVELOPMENT,
		qovery.ENVIRONMENTMODEENUM_STAGING,
		qovery.ENVIRONMENTMODEENUM_PRODUCTION,
		qovery.ENVIRONMENTMODEENUM_PREVIEW,
	}
	for _, mode := range modes {
		t.Run(string(mode), func(t *testing.T) {
			env := &qovery.Environment{Name: "my-env", Mode: mode}

			for _, isolated := range []*bool{nil, boolPtr(true), boolPtr(false)} {
				body := editRequestBody(t, environmentEditRequest(env, "", "", isolated))
				assert.Equal(t, string(mode), body["mode"])
				assert.Equal(t, "my-env", body["name"])
			}
		})
	}
}

func TestEnvironmentEditRequestFlags(t *testing.T) {
	env := &qovery.Environment{Name: "my-env", Mode: qovery.ENVIRONMENTMODEENUM_PREVIEW}

	renamed := editRequestBody(t, environmentEditRequest(env, "new-name", "", boolPtr(true)))
	assert.Equal(t, "new-name", renamed["name"])
	assert.Equal(t, "PREVIEW", renamed["mode"])

	retyped := editRequestBody(t, environmentEditRequest(env, "", "production", nil))
	assert.Equal(t, "my-env", retyped["name"])
	assert.Equal(t, "PRODUCTION", retyped["mode"])
	assert.NotContains(t, retyped, "isolated")

	unknownType := editRequestBody(t, environmentEditRequest(env, "", "preview", nil))
	assert.Equal(t, "DEVELOPMENT", unknownType["mode"])
}

func TestEnvironmentUpdateCmdRefusesPositionalArgs(t *testing.T) {
	require.Error(t, environmentUpdateCmd.Args(environmentUpdateCmd, []string{"false"}))
	require.NoError(t, environmentUpdateCmd.Args(environmentUpdateCmd, nil))
}

func TestEnvironmentIsolationCommandKeepsTheUserFlags(t *testing.T) {
	cases := []struct {
		organization, project, environment, want string
	}{
		{"", "", "my-env", "qovery environment isolation -e my-env"},
		{"my-org", "my-project", "my-env", "qovery environment isolation --organization my-org --project my-project -e my-env"},
		{"", "my-project", "my-env", "qovery environment isolation --project my-project -e my-env"},
		{"My Org", "", "my env", "qovery environment isolation --organization 'My Org' -e 'my env'"},
		{"", "", "it's $HOME", `qovery environment isolation -e 'it'\''s $HOME'`},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, environmentIsolationCommand(c.organization, c.project, c.environment))
	}
}
