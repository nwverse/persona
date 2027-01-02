// Compiled in the real resolution fixture package with go test -overlay.
package proto

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The Go reader covers action identity, mode, authentication and both nullable
// booleans. The caller also checks the full documents for content requirements.
func TestNativeApprovalReference(t *testing.T) {
	rows := answerFixtures(t, "approval")
	if len(rows) != 80 {
		t.Fatalf("got %d policy cells, want 80", len(rows))
	}
	out, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("PERSONA_FRAME_TRACE"), "approval.json"), out, 0600); err != nil {
		t.Fatal(err)
	}
}
