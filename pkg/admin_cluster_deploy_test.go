package pkg

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/qovery/qovery-cli/utils"
)

// deployAPI serves the organization probe of utils.GetAccessToken, the cluster status, its deployment history, and
// the deploy request, which answers each status of deployStatuses in turn (the last one repeats) with deployment d-new.
// The history holds d-old before the start, then historyAfterStart (d-new ended well when empty).
type deployAPI struct {
	deployStatuses    []int
	deployTokens      []string
	statusReads       int
	historyReads      int
	historyAfterStart string
}

func (api *deployAPI) handler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/organization":
		_, _ = w.Write([]byte(organizationListJSON))
	case r.Method == http.MethodGet && r.URL.Path == "/organization/org-1/cluster/c-1/status":
		api.statusReads++
		_, _ = w.Write([]byte(deployedClusterStatusJSON))
	case r.Method == http.MethodGet && r.URL.Path == "/organization/org-1/cluster/c-1/deploymentHistoryV2":
		api.historyReads++
		switch {
		case api.historyReads == 1:
			_, _ = w.Write([]byte(historyJSON(rowJSON("d-old", "SUCCESS", oldRowTime))))
		case api.historyAfterStart != "":
			_, _ = w.Write([]byte(api.historyAfterStart))
		default:
			_, _ = w.Write([]byte(historyJSON(rowJSON("d-new", "SUCCESS", newRowTime), rowJSON("d-old", "SUCCESS", oldRowTime))))
		}
	case r.Method == http.MethodPost && r.URL.Path == "/cluster/deploy/c-1":
		api.deployTokens = append(api.deployTokens, r.Header.Get("Authorization"))
		w.WriteHeader(api.deployStatuses[min(len(api.deployTokens), len(api.deployStatuses))-1])
		_, _ = w.Write([]byte(`{"id":"d-new","cluster_id":"c-1"}`))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// setupDeploy serves api as both the Qovery API and the admin API, and renews the stored token on each sign-in
func setupDeploy(t *testing.T, api *deployAPI) *authFixture {
	t.Helper()
	fixture := setupAuth(t, api.handler)
	t.Setenv("ADMIN_URL", os.Getenv("QOVERY_API_URL"))
	storeAccessToken(t, "expired-token")
	requestUserToAuthenticate = func() {
		fixture.interactiveLogins++
		storeAccessToken(t, "renewed-token")
	}
	return fixture
}

func deployOneCluster(t *testing.T) *ClusterBatchDeployResult {
	t.Helper()
	service, err := NewAdminClusterBatchDeployServiceImpl(true, 1, 0, "batch", "", true, time.Hour, 0)
	require.NoError(t, err)
	result, err := service.Deploy([]ClusterDetails{{OrganizationId: "org-1", ClusterId: "c-1"}})
	require.NoError(t, err)
	return result
}

func TestDeploySignsInAgainAndRetriesTheStartOnceAfterA401(t *testing.T) {
	api := &deployAPI{deployStatuses: []int{http.StatusUnauthorized, http.StatusOK}}
	fixture := setupDeploy(t, api)

	result := deployOneCluster(t)

	assert.Equal(t, 1, fixture.interactiveLogins)
	assert.Equal(t, []string{"Bearer expired-token", "Bearer renewed-token"}, api.deployTokens)
	require.Len(t, result.ProcessedClusters, 1)
	assert.Equal(t, "DEPLOYED", result.ProcessedClusters[0].CurrentStatus)
	assert.Empty(t, result.ClustersWithoutResult)
}

func TestDeployEndsARefusedStartAtOnceWithoutPolling(t *testing.T) {
	for name, statuses := range map[string][]int{
		"second 401": {http.StatusUnauthorized},
		"400":        {http.StatusBadRequest},
		"404":        {http.StatusNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			api := &deployAPI{deployStatuses: statuses}
			setupDeploy(t, api)

			result := deployOneCluster(t)

			assert.Equal(t, 1, api.statusReads, "only the read before the start")
			assert.Empty(t, result.ProcessedClusters)
			require.Len(t, result.ClustersWithoutResult, 1)
			assert.Equal(t, "TRIGGER_REFUSED", result.ClustersWithoutResult[0].CurrentStatus)
		})
	}
}

func TestDeployFollowsTheOwnNewRowOfAStartAnsweredWithA5xx(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			api := &deployAPI{deployStatuses: []int{status}}
			setupDeploy(t, api)

			result := deployOneCluster(t)

			assert.Len(t, api.deployTokens, 1, "the start is never sent again")
			assert.Equal(t, 1, api.statusReads, "only the read before the start")
			assert.Equal(t, 2, api.historyReads, "the read before the start, then the read that finds the run's row ended")
			assert.Empty(t, result.ClustersWithoutResult)
			require.Len(t, result.ProcessedClusters, 1)
			assert.Equal(t, "DEPLOYED", result.ProcessedClusters[0].CurrentStatus)
		})
	}
}

func TestDeployEndsAStartAnsweredWithA5xxAndNoOwnNewRowAsUnconfirmed(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			api := &deployAPI{deployStatuses: []int{status}, historyAfterStart: historyJSON(rowJSON("d-old", "SUCCESS", oldRowTime))}
			setupDeploy(t, api)

			result := deployOneCluster(t)

			assert.Len(t, api.deployTokens, 1, "the start is never sent again")
			assert.Equal(t, 1, api.statusReads, "only the read before the start")
			assert.Equal(t, 3, api.historyReads, "the read before the start, then two reads with no new row of the run")
			assert.Empty(t, result.ProcessedClusters)
			require.Len(t, result.ClustersWithoutResult, 1)
			assert.Equal(t, "START_UNCONFIRMED", result.ClustersWithoutResult[0].CurrentStatus)
		})
	}
}

func TestDeployEndsAStartAnsweredWithA5xxAfterTheSignInAsUnconfirmed(t *testing.T) {
	api := &deployAPI{deployStatuses: []int{http.StatusUnauthorized, http.StatusBadGateway}, historyAfterStart: historyJSON(rowJSON("d-old", "SUCCESS", oldRowTime))}
	fixture := setupDeploy(t, api)

	result := deployOneCluster(t)

	assert.Equal(t, 1, fixture.interactiveLogins)
	assert.Equal(t, []string{"Bearer expired-token", "Bearer renewed-token"}, api.deployTokens)
	assert.Equal(t, 1, api.statusReads, "only the read before the start")
	assert.Empty(t, result.ProcessedClusters)
	require.Len(t, result.ClustersWithoutResult, 1)
	assert.Equal(t, "START_UNCONFIRMED", result.ClustersWithoutResult[0].CurrentStatus)
}

func TestDeployEndsAStartWithNoAnswerAsUnconfirmed(t *testing.T) {
	api := &deployAPI{deployStatuses: []int{http.StatusOK}, historyAfterStart: historyJSON(rowJSON("d-old", "SUCCESS", oldRowTime))}
	setupDeploy(t, api)
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Setenv("ADMIN_URL", "http://"+closed.Addr().String())
	require.NoError(t, closed.Close())

	result := deployOneCluster(t)

	assert.Equal(t, 1, api.statusReads, "only the read before the start")
	assert.Equal(t, 3, api.historyReads, "the read before the start, then two reads with no new row of the run")
	assert.Empty(t, result.ProcessedClusters)
	require.Len(t, result.ClustersWithoutResult, 1)
	assert.Equal(t, "START_UNCONFIRMED", result.ClustersWithoutResult[0].CurrentStatus)
}

func TestStartClusterDeploymentTimesOut(t *testing.T) {
	setupAuth(t, serveJSON(http.StatusOK, organizationListJSON))
	storeAccessToken(t, "token")
	unblock := make(chan struct{})
	silent := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-unblock }))
	t.Cleanup(silent.Close)
	t.Cleanup(func() { close(unblock) })

	start, _, err := startClusterDeployment(silent.URL+"/cluster/deploy/c-1", false, 200*time.Millisecond)

	assert.Equal(t, clusterStartUnconfirmed, start)
	require.Error(t, err)
	assert.True(t, strings.HasSuffix(err.Error(), "(Client.Timeout exceeded while awaiting headers)"), err.Error())
}

func TestStartClusterDeploymentWithoutATokenStopsTheCommand(t *testing.T) {
	setupAuth(t, noAPICallExpected(t))

	start, _, err := startClusterDeployment("http://127.0.0.1:1/cluster/deploy/c-1", false, time.Second)

	assert.Equal(t, clusterStartTokenError, start)
	assert.Error(t, err)
}

func TestUpgradeWithNoAnswerIsUnconfirmed(t *testing.T) {
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := closed.Addr().String()
	require.NoError(t, closed.Close())
	t.Setenv("QOVERY_API_URL", "http://"+addr)
	client := utils.GetQoveryClient("Bearer", "token")
	service, err := NewAdminClusterBatchDeployServiceImpl(true, 1, 0, "batch", "1.36", true, time.Hour, 0)
	require.NoError(t, err)

	start, err := service.upgradeCluster(&client, "c-1")

	assert.Equal(t, clusterStartUnconfirmed, start)
	require.Error(t, err)
	assert.Equal(t, `Post "http://`+addr+`/cluster/c-1/upgrade": dial tcp `+addr+`: connect: connection refused`, err.Error())
}

func TestUpgradeAnsweredWithA5xxIsUnconfirmedAndWithA4xxRefused(t *testing.T) {
	for status, want := range map[int]clusterStart{
		http.StatusInternalServerError: clusterStartUnconfirmed,
		http.StatusBadGateway:          clusterStartUnconfirmed,
		http.StatusServiceUnavailable:  clusterStartUnconfirmed,
		http.StatusGatewayTimeout:      clusterStartUnconfirmed,
		http.StatusBadRequest:          clusterStartRefused,
		http.StatusNotFound:            clusterStartRefused,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			upgrades := 0
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/cluster/c-1/upgrade" {
					upgrades++
				}
				w.WriteHeader(status)
			}))
			t.Cleanup(api.Close)
			t.Setenv("QOVERY_API_URL", api.URL)
			client := utils.GetQoveryClient("Bearer", "token")
			service, err := NewAdminClusterBatchDeployServiceImpl(true, 1, 0, "batch", "1.36", true, time.Hour, 0)
			require.NoError(t, err)

			start, err := service.upgradeCluster(&client, "c-1")

			assert.Equal(t, want, start)
			assert.Equal(t, 1, upgrades)
			require.Error(t, err)
			assert.Contains(t, err.Error(), strconv.Itoa(status))
		})
	}
}
