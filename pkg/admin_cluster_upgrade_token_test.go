package pkg

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/qovery/qovery-cli/utils"
)

const deployedClusterStatusJSON = `{"cluster_id":"c-1","status":"DEPLOYED","is_deployed":true,"reason":"UNSPECIFIED"}`
const deployingClusterStatusJSON = `{"cluster_id":"c-1","status":"DEPLOYING","is_deployed":true,"reason":"UNSPECIFIED"}`

func TestUpgradeUsesTheTokenRenewedAfterStartup(t *testing.T) {
	var upgradesWithRenewedToken, upgradesWithExpiredToken int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		renewedToken := strings.Contains(r.Header.Get("Authorization"), "renewed-token")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/organization/org-1/cluster/c-1/status":
			_, _ = w.Write([]byte(deployedClusterStatusJSON))
		case r.Method == http.MethodPost && r.URL.Path == "/cluster/c-1/upgrade" && renewedToken:
			upgradesWithRenewedToken++
			_, _ = w.Write([]byte(deployingClusterStatusJSON))
		case r.Method == http.MethodPost && r.URL.Path == "/cluster/c-1/upgrade":
			upgradesWithExpiredToken++
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("QOVERY_API_URL", server.URL)
	t.Setenv("QOVERY_CLI_ACCESS_TOKEN", "startup-token")

	service, err := NewAdminClusterBatchDeployServiceImpl(true, 1, 0, "batch", "1.36", true)
	require.NoError(t, err)
	// the token read at startup is replaced before the upgrade call
	t.Setenv("QOVERY_CLI_ACCESS_TOKEN", "renewed-token")

	result, err := service.Deploy([]ClusterDetails{{OrganizationId: "org-1", ClusterId: "c-1", ClusterK8sVersion: "1.35"}})
	require.NoError(t, err)

	assert.Equal(t, 0, upgradesWithExpiredToken)
	assert.Equal(t, 1, upgradesWithRenewedToken)
	assert.Len(t, result.ProcessedClusters, 1)
}

func TestUpgradeRetriesWithTheStoredTokenRenewedAfterA401(t *testing.T) {
	var upgradesWithRenewedToken, upgradesWithExpiredToken int
	fixture := setupAuth(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		renewedToken := strings.Contains(r.Header.Get("Authorization"), "renewed-token")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/organization":
			_, _ = w.Write([]byte(organizationListJSON))
		case r.Method == http.MethodGet && r.URL.Path == "/organization/org-1/cluster/c-1/status":
			_, _ = w.Write([]byte(deployedClusterStatusJSON))
		case r.Method == http.MethodPost && r.URL.Path == "/cluster/c-1/upgrade" && renewedToken:
			upgradesWithRenewedToken++
			_, _ = w.Write([]byte(deployingClusterStatusJSON))
		case r.Method == http.MethodPost && r.URL.Path == "/cluster/c-1/upgrade":
			upgradesWithExpiredToken++
			storeAccessToken(t, "renewed-token")
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	storeAccessToken(t, "expired-token")

	service, err := NewAdminClusterBatchDeployServiceImpl(true, 1, 0, "batch", "1.36", true)
	require.NoError(t, err)

	result, err := service.Deploy([]ClusterDetails{{OrganizationId: "org-1", ClusterId: "c-1", ClusterK8sVersion: "1.35"}})
	require.NoError(t, err)

	assert.Equal(t, 1, upgradesWithExpiredToken)
	assert.Equal(t, 1, upgradesWithRenewedToken)
	assert.Equal(t, 0, fixture.interactiveLogins)
	assert.Len(t, result.ProcessedClusters, 1)
}

func storeAccessToken(t *testing.T, token string) {
	t.Helper()
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	dir := filepath.Join(home, ".qovery")
	require.NoError(t, os.MkdirAll(dir, 0700))
	bytes, err := json.Marshal(utils.QoveryContext{
		AccessToken:           utils.AccessToken(token),
		AccessTokenExpiration: time.Now().Add(time.Hour),
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, utils.ContextFileName+".json"), bytes, utils.ContextFilePermissions))
}
