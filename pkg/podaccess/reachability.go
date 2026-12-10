package podaccess

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/qovery/qovery-cli/utils"
)

const reachabilityTTL = 10 * time.Minute

// reachability remembers per cluster, for 10 minutes, why its API can't be reached. It holds no token, URL or CA.
type reachability struct {
	path string
	now  func() time.Time
}

type unreachable struct {
	Reason string    `json:"reason"`
	Until  time.Time `json:"until"`
}

func defaultReachability() *reachability {
	dir, err := utils.QoveryDirPath()
	if err != nil {
		return &reachability{now: time.Now}
	}
	return &reachability{path: filepath.Join(dir, "pod-access-reachability.json"), now: time.Now}
}

func (r *reachability) entries() map[string]unreachable {
	var entries map[string]unreachable
	data, err := os.ReadFile(r.path)
	if err != nil || json.Unmarshal(data, &entries) != nil || entries == nil {
		return map[string]unreachable{}
	}
	return entries
}

func (r *reachability) lookup(clusterID string) (string, bool) {
	if r.path == "" || clusterID == "" {
		return "", false
	}
	entry, ok := r.entries()[clusterID]
	if !ok || !r.now().Before(entry.Until) {
		return "", false
	}
	return entry.Reason, true
}

// remember is best effort: the cache only saves q-core calls.
func (r *reachability) remember(clusterID, reason string) {
	if r.path == "" || clusterID == "" {
		return
	}
	entries := r.entries()
	now := r.now()
	for id, entry := range entries {
		if !now.Before(entry.Until) {
			delete(entries, id)
		}
	}
	entries[clusterID] = unreachable{Reason: reason, Until: now.Add(reachabilityTTL)}
	data, err := json.Marshal(entries)
	if err != nil || os.MkdirAll(filepath.Dir(r.path), 0o700) != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(r.path), ".pod-access-reachability-*")
	if err != nil {
		return
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil && closeErr == nil {
		_ = os.Rename(tmp.Name(), r.path)
	}
}
