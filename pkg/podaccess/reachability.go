package podaccess

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/qovery/qovery-cli/utils"
)

const reachabilityTTL = 10 * time.Minute

// A cluster id names a file: anything but a plain id is never cached.
var cacheableClusterID = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// reachability remembers per cluster, for 10 minutes, why its API can't be reached. Each cluster has its own file,
// written with an atomic rename, so CLIs running side by side never undo each other. It holds no token, URL or CA.
type reachability struct {
	dir string
	now func() time.Time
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
	return &reachability{dir: filepath.Join(dir, "pod-access-reachability"), now: time.Now}
}

func (r *reachability) path(clusterID string) (string, bool) {
	if r.dir == "" || !cacheableClusterID.MatchString(clusterID) {
		return "", false
	}
	return filepath.Join(r.dir, clusterID+".json"), true
}

func (r *reachability) lookup(clusterID string) (string, bool) {
	path, ok := r.path(clusterID)
	if !ok {
		return "", false
	}
	var entry unreachable
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &entry) != nil || entry.Reason == "" {
		return "", false
	}
	// An expired file stays for remember to replace: removing it could delete the fresh one another CLI just wrote.
	if !r.now().Before(entry.Until) {
		return "", false
	}
	return entry.Reason, true
}

// remember is best effort: the cache only saves q-core calls.
func (r *reachability) remember(clusterID, reason string) {
	path, ok := r.path(clusterID)
	if !ok {
		return
	}
	data, err := json.Marshal(unreachable{Reason: reason, Until: r.now().Add(reachabilityTTL)})
	if err != nil || os.MkdirAll(r.dir, 0o700) != nil {
		return
	}
	tmp, err := os.CreateTemp(r.dir, ".tmp-*")
	if err != nil {
		return
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil && closeErr == nil {
		_ = os.Rename(tmp.Name(), path)
	}
}
