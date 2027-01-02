package kb

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

const pendingWritesDirName = ".pending-writes"

// HoldPendingWritesForProjects isolates private pending writes that name one
// of the permanently removed project identities. It is fail-closed: a match
// renames the queue record to .held for review, so a later replay cannot
// recreate content whose deletion was made permanent by trash pruning or
// source forgetting.
func (s *Store) HoldPendingWritesForProjects(identities ...string) {
	if s == nil || s.readOnly {
		return
	}
	wanted := make(map[string]bool, len(identities))
	for _, identity := range identities {
		if identity != "" {
			wanted[identity] = true
		}
	}
	if len(wanted) == 0 {
		return
	}
	dir := filepath.Join(s.Dir, pendingWritesDirName)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".pending") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var head struct {
			Args json.RawMessage `json:"args"`
		}
		if json.Unmarshal(raw, &head) != nil {
			continue
		}
		var args struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if json.Unmarshal(head.Args, &args) != nil || args.Kind != KindProject {
			continue
		}
		if wanted[args.ID] || wanted[args.Name] {
			_ = os.Rename(path, path+".held")
		}
	}
}
