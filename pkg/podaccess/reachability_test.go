package podaccess

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testReachability(t *testing.T, now *time.Time) *reachability {
	t.Helper()
	return &reachability{path: filepath.Join(t.TempDir(), "pod-access-reachability.json"), now: func() time.Time { return *now }}
}

func TestReachabilityCachedTenMinutes(t *testing.T) {
	now := serverDate
	cache := testReachability(t, &now)
	cache.remember("cluster-1", reasonAPIUnreachable)

	now = serverDate.Add(reachabilityTTL - time.Second)
	reason, ok := cache.lookup("cluster-1")

	assert.True(t, ok)
	assert.Equal(t, reasonAPIUnreachable, reason)
	_, ok = cache.lookup("cluster-2")
	assert.False(t, ok)
}

func TestReachabilityExpiredEntryIgnored(t *testing.T) {
	now := serverDate
	cache := testReachability(t, &now)
	cache.remember("cluster-1", reasonTLSUntrusted)

	now = serverDate.Add(reachabilityTTL)
	_, ok := cache.lookup("cluster-1")

	assert.False(t, ok)
}

func TestReachabilityFileHoldsNoSecret(t *testing.T) {
	now := serverDate
	cache := testReachability(t, &now)

	cache.remember("cluster-1", reasonAPIUnreachable)

	data, err := os.ReadFile(cache.path)
	require.NoError(t, err)
	assert.JSONEq(t, `{"cluster-1": {"reason": "api_unreachable", "until": "2026-12-10T10:10:00Z"}}`, string(data))
	if runtime.GOOS != "windows" {
		info, err := os.Stat(cache.path)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
}

func TestReachabilityRewritesAnUnreadableFile(t *testing.T) {
	for _, content := range []string{"null", "not json"} {
		now := serverDate
		cache := testReachability(t, &now)
		require.NoError(t, os.WriteFile(cache.path, []byte(content), 0o600))

		cache.remember("cluster-1", reasonAPIUnreachable)

		reason, ok := cache.lookup("cluster-1")
		assert.True(t, ok, content)
		assert.Equal(t, reasonAPIUnreachable, reason, content)
	}
}

func TestReachabilityLivesInQoveryDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	assert.Equal(t, filepath.Join(home, ".qovery", "pod-access-reachability.json"), defaultReachability().path)
}
