package codexapptest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
)

func WriteAppRollout(t *testing.T, home, id, cwd string, written time.Time) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", written.Format("2006"), written.Format("01"), written.Format("02"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "rollout-"+written.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
	meta := fmt.Sprintf(`{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":%q,"cwd":%q,"originator":"Codex Desktop","source":"vscode"}}`, id, cwd)
	if err := os.WriteFile(p, []byte(meta+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, written, written); err != nil {
		t.Fatal(err)
	}
	return p
}

// AgeDirs dates every directory under root an hour back, as directories last changed long before a look.
func AgeDirs(t testing.TB, root string) {
	t.Helper()
	old := time.Now().Add(-time.Hour)
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		return os.Chtimes(p, old, old)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// CountRolloutGlobs counts, until the test ends, rolloutPath's globs under home: perID for one thread's id
// (rollout-*-<id>*.jsonl*, across history), listings for one directory a new rollout appears in (rollout-*.jsonl*;
// the trailing * takes in a rollout Codex compressed to .jsonl.zst, #17768).
func CountRolloutGlobs(t *testing.T, home string) (perID, listings *atomic.Int64) {
	t.Helper()
	perID, listings = new(atomic.Int64), new(atomic.Int64)
	glob := codexhistory.RolloutGlob
	codexhistory.RolloutGlob = func(pattern string) ([]string, error) {
		if strings.HasPrefix(pattern, home+string(filepath.Separator)) {
			if filepath.Base(pattern) == "rollout-*.jsonl*" {
				listings.Add(1)
			} else {
				perID.Add(1)
			}
		}
		return glob(pattern)
	}
	t.Cleanup(func() { codexhistory.RolloutGlob = glob })
	return perID, listings
}
