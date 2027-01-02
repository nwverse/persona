// Loaded into the server by the opt-in Go test overlay only.
package capabilitymatrix

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestNativeCapabilitiesReference(t *testing.T) {
	dir := os.Getenv("PERSONA_REPLAY_DIR")
	data, err := os.ReadFile(filepath.Join(dir, "capabilities.json"))
	if err != nil {
		t.Fatal(err)
	}
	var snapshots []assistantwire.CapabilityMatrixSnapshot
	if err := json.Unmarshal(data, &snapshots); err != nil {
		t.Fatal(err)
	}
	results := make([]assistantwire.CapabilityMatrix, len(snapshots))
	for i, snapshot := range snapshots {
		results[i] = Build(snapshot)
	}
	raw, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "capabilities.out"), raw, 0600); err != nil {
		t.Fatal(err)
	}
}
