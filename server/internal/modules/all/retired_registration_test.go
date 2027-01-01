//go:build !persona_core_only && !persona_without_github

package all

import (
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
)

// The program table is populated at build time. If registration failed,
// neither the importer nor the missing-row backfill may take its place.
func TestRetiredRegistrationFailure(t *testing.T) {
	d := retiredUninstallDB(t)
	proofs, _ := extension.RetiredBuiltinEvidence("github")
	seedRetiredEvidence(t, d, "github", proofs)
	before := importSnapshot(t, d)
	restartImport(t, d, t.TempDir())
	if importSnapshot(t, d) != before {
		t.Fatal("a compiled program was treated as retired after registration failed")
	}
}
