package codexstart_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
)

func TestPersistentEffortNeedsModelCatalog(t *testing.T) {
	for _, tc := range []struct {
		name    string
		levels  []string
		known   bool
		effort  string
		allowed bool
	}{
		{"unknown", nil, false, "persistent", false},
		{"ordinary fallback", nil, false, "ultra", true},
		{"known empty", nil, true, "ultra", false},
		{"unadvertised", []string{"medium", "ultra"}, true, "persistent", false},
		{"advertised", []string{"medium", "ultra", "persistent"}, true, "persistent", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := codexstart.CheckEffort(tc.levels, tc.known, "example", tc.effort)
			if (err == nil) != tc.allowed {
				t.Fatalf("allowed=%v, got %v", tc.allowed, err)
			}
		})
	}
}
