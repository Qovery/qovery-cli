package pkg

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsRunningVersionOrNewer(t *testing.T) {
	cases := []struct {
		current, target string
		want            bool
	}{
		{"1.36", "1.36", true},
		{"1.37", "1.36", true},
		{"2.0", "1.36", true},
		{"1.36.2", "1.36", true},
		{"v1.36", "1.36", true},
		{"1.35", "1.36", false},
		{"1.9", "1.36", false},
		{"", "1.36", false},
		{"unknown", "1.36", false},
		{"1.36", "latest", false},
		{"-1.36", "1.36", false},
		{"1.36", "-1.36", false},
		{"+1.36", "1.36", false},
		{"1.+36", "1.36", false},
	}
	for _, c := range cases {
		t.Run(c.current+"_vs_"+c.target, func(t *testing.T) {
			assert.Equal(t, c.want, isRunningVersionOrNewer(c.current, c.target))
		})
	}
}

func TestSplitClustersAlreadyOnVersion(t *testing.T) {
	clusters := []ClusterDetails{
		{ClusterId: "a", ClusterK8sVersion: "1.35"},
		{ClusterId: "b", ClusterK8sVersion: "1.36"},
		{ClusterId: "c", ClusterK8sVersion: "1.37"},
		{ClusterId: "d", ClusterK8sVersion: ""},
	}
	toUpgrade, alreadyOnVersion := splitClustersAlreadyOnVersion(clusters, "1.36")
	assert.Equal(t, []string{"a", "d"}, clusterIds(toUpgrade))
	assert.Equal(t, []string{"b", "c"}, clusterIds(alreadyOnVersion))
}

func clusterIds(clusters []ClusterDetails) []string {
	ids := []string{}
	for _, c := range clusters {
		ids = append(ids, c.ClusterId)
	}
	return ids
}
