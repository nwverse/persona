package launchers

import (
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
)

func TestCrossManagedProfileEnvSkipsAPIKeyApproval(t *testing.T) {
	nodeDir := t.TempDir()
	otherProfile := filepath.Join(nodeDir, "profiles", "gw-a")
	ownProfile := filepath.Join(nodeDir, "profiles", "gw-b")
	externalProfile := t.TempDir()
	if !launchers.CrossManagedProfileEnv([]string{"CLAUDE_CONFIG_DIR=" + otherProfile}, "gw-b", nodeDir) {
		t.Fatal("other managed launcher profile must be detected as cross-profile")
	}
	if launchers.CrossManagedProfileEnv([]string{"CLAUDE_CONFIG_DIR=" + ownProfile}, "gw-b", nodeDir) {
		t.Fatal("own managed profile must not be flagged as cross-profile")
	}
	if launchers.CrossManagedProfileEnv([]string{"CLAUDE_CONFIG_DIR=" + externalProfile}, "gw-b", nodeDir) {
		t.Fatal("non-Persona config dir must not be flagged as cross-profile")
	}
	if launchers.CrossManagedProfileEnv(nil, "gw-b", nodeDir) {
		t.Fatal("unset CLAUDE_CONFIG_DIR must not be flagged as cross-profile")
	}
}
