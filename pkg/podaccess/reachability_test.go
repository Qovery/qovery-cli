package podaccess

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testReachability(t *testing.T, now *time.Time) *reachability {
	t.Helper()
	return &reachability{dir: filepath.Join(t.TempDir(), "pod-access-reachability"), now: func() time.Time { return *now }}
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
	_, err := os.Stat(filepath.Join(cache.dir, "cluster-1.json"))
	assert.True(t, os.IsNotExist(err), "the expired entry's file is removed")
}

func TestReachabilityFileHoldsNoSecret(t *testing.T) {
	now := serverDate
	cache := testReachability(t, &now)

	cache.remember("cluster-1", reasonAPIUnreachable)

	path := filepath.Join(cache.dir, "cluster-1.json")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.JSONEq(t, `{"reason": "api_unreachable", "until": "2026-12-10T10:10:00Z"}`, string(data))
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
}

func TestReachabilityRewritesAnUnreadableFile(t *testing.T) {
	for _, content := range []string{"null", "not json"} {
		now := serverDate
		cache := testReachability(t, &now)
		require.NoError(t, os.MkdirAll(cache.dir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(cache.dir, "cluster-1.json"), []byte(content), 0o600))

		_, cached := cache.lookup("cluster-1")
		cache.remember("cluster-1", reasonAPIUnreachable)

		assert.False(t, cached, content)
		reason, ok := cache.lookup("cluster-1")
		assert.True(t, ok, content)
		assert.Equal(t, reasonAPIUnreachable, reason, content)
	}
}

func TestReachabilityKeepsEveryClusterOfParallelCLIs(t *testing.T) {
	now := serverDate
	first := testReachability(t, &now)
	second := &reachability{dir: first.dir, now: first.now}
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(2)
		go func() { defer wg.Done(); first.remember("cluster-a", reasonAPIUnreachable) }()
		go func() { defer wg.Done(); second.remember("cluster-b", reasonTLSUntrusted) }()
	}
	wg.Wait()

	a, okA := second.lookup("cluster-a")
	b, okB := first.lookup("cluster-b")

	assert.True(t, okA && okB)
	assert.Equal(t, reasonAPIUnreachable, a)
	assert.Equal(t, reasonTLSUntrusted, b)
}

func TestReachabilityNeverCachesAPathLikeID(t *testing.T) {
	now := serverDate
	cache := testReachability(t, &now)

	cache.remember("../outside", reasonAPIUnreachable)

	_, ok := cache.lookup("../outside")
	assert.False(t, ok)
	_, err := os.Stat(filepath.Join(filepath.Dir(cache.dir), "outside.json"))
	assert.True(t, os.IsNotExist(err))
}

func TestReachabilityLivesInQoveryDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	assert.Equal(t, filepath.Join(home, ".qovery", "pod-access-reachability"), defaultReachability().dir)
}
