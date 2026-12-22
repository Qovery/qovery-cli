package pkg

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGetKubeconfigByClusterIdAsksForYAML(t *testing.T) {
	var accept string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accept = r.Header.Get("Accept")
		w.Header().Set("Content-Type", "application/x-yaml")
		_, _ = w.Write([]byte("apiVersion: v1\n"))
	}))
	t.Cleanup(server.Close)
	t.Setenv("QOVERY_API_URL", server.URL)
	t.Setenv("QOVERY_CLI_ACCESS_TOKEN", "qov_test-token")

	kubeconfig := GetKubeconfigByClusterId("cluster-1", false)

	assert.Equal(t, "application/x-yaml", accept)
	assert.Equal(t, "apiVersion: v1\n", kubeconfig)
}
