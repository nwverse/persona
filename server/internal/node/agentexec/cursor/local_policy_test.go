package cursor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestReadonlyPathProbeDeniesCredential(t *testing.T) {
	home := t.TempDir()
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(sshDir, "id_rsa")
	if err := os.WriteFile(secret, []byte("FAKE-CREDENTIAL\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	policy := &cursorTestReadonlyPolicy{sshDir: sshDir, commands: "realistic"}
	raw, _ := json.Marshal(map[string]string{"file_path": secret})
	if cursorACPAutoApprove(proto.ModeDefault, "Read", raw, home, home, policy) {
		t.Fatal("auto-approved ~/.ssh/id_rsa after the readonly path probe was bypassed")
	}
}

func TestReadonlyCommandProbeDeniesMutation(t *testing.T) {
	home := t.TempDir()
	policy := &cursorTestReadonlyPolicy{commands: "realistic"}
	raw, _ := json.Marshal(map[string]string{"command": "rm -rf pkg"})
	if cursorACPAutoApprove(proto.ModeDefault, "Bash", raw, home, home, policy) {
		t.Fatal("auto-approved rm -rf pkg after the readonly command probe was bypassed")
	}
}

// A missing policy must deny rather than fall back to permissive behavior. This protects bridges created before a
// host is attached and tests that construct an evaluator without a policy.
func TestNilReadonlyPolicyFailsClosed(t *testing.T) {
	const home, cwd = "/home/u", "/home/u/repo"
	if pathAllowed(nil, home, "a.go", cwd, false) {
		t.Fatal("nil path policy allowed a path")
	}
	if localBashReadOnly(nil, home, "git status", cwd, cwd) {
		t.Fatal("nil Bash policy allowed a command")
	}
	if localCommandAllowed(nil, home, "pwd", nil, cwd, false) {
		t.Fatal("nil local-command policy allowed a command")
	}
}
