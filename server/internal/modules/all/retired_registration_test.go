//go:build !persona_core_only

package all

import (
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
)

// The program table is populated at build time. If registration failed,
// neither the importer nor the missing-row backfill may take its place. The
// bundled github program was retired (#51965), so the compiled-but-unregistered
// state is simulated through the build-presence lookup; the real list and
// lookup are restored when the test ends.
func TestRetiredRegistrationFailure(t *testing.T) {
	entries := retiredBuiltins(extension.NewRetiredEvidence(extension.RetiredEvidencePriorManager, ""))
	entries["cache-monitor"] = extension.NewRetiredImport(retiredCacheMonitorManifest)
	entries["weekly-review"] = extension.NewRetiredImport(retiredWeeklyReviewManifest)
	extension.SetRetiredBuiltins(entries, func(id string) bool { return id == "github" })
	t.Cleanup(func() {
		extension.SetRetiredBuiltins(entries, programInBuild)
	})

	d := retiredUninstallDB(t)
	proofs, _ := extension.RetiredBuiltinEvidence("github")
	seedRetiredEvidence(t, d, "github", proofs)
	before := importSnapshot(t, d)
	restartImport(t, d, t.TempDir())
	if importSnapshot(t, d) != before {
		t.Fatal("a compiled program was treated as retired after registration failed")
	}
}
