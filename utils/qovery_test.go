package utils

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWithAcceptOverridesOnlyItsOwnCall(t *testing.T) {
	var accepts []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accepts = append(accepts, r.Header.Get("Accept"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"isolated":true,"state":"APPLIED","reason":null}`))
	}))
	t.Cleanup(server.Close)
	t.Setenv("QOVERY_API_URL", server.URL)
	client := GetQoveryClient("Token", "test-token")

	_, _, err := client.EnvironmentMainCallsAPI.GetEnvironmentNetworkIsolationStatus(WithAccept(context.Background(), "application/x-yaml"), "env-1").Execute()
	require.NoError(t, err)
	_, _, err = client.EnvironmentMainCallsAPI.GetEnvironmentNetworkIsolationStatus(context.Background(), "env-1").Execute()
	require.NoError(t, err)

	assert.Equal(t, []string{"application/x-yaml", "application/json"}, accepts)
}
