package local

import (
	"github.com/nwverse/persona/server/internal/node/codexrewrite"
	"path/filepath"
	"slices"
	"time"
)

const CodexWindow = 14 * 24 * time.Hour

// allRolloutPaths is every rollout file of a home on disk, whenever it was written, archived ones too: what a token
// usage backfill reaching further back than rollouts' two weeks reads.
func allRolloutPaths(home string) []string {
	paths, _ := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*.jsonl*"))
	archived, _ := filepath.Glob(filepath.Join(home, "archived_sessions", "rollout-*.jsonl*"))
	return slices.DeleteFunc(append(paths, archived...), func(path string) bool { return codexrewrite.RolloutID(path) == "" })
}
