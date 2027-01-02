package agy

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// signInAssignmentTokenHome mirrors the node root agyTokenHome fixture: a HOME whose
// agy data directory holds the legacy token file when token is true.
func signInAssignmentTokenHome(t *testing.T, token bool) (home, dataDir string) {
	t.Helper()
	home = t.TempDir()
	dataDir = filepath.Join(home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if token {
		if err := os.WriteFile(filepath.Join(dataDir, "antigravity-oauth-token"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home, dataDir
}

// TestAgyFileSignInAssignmentLetsAnExplicitValueWin moved from
// internal/node/agy_file_signin_test.go (#33387, W6-5): FileSignInAssignment is the
// package's pure shell-assignment rule for the agy token file.
func TestAgyFileSignInAssignmentLetsAnExplicitValueWin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh")
	}
	_, dataDir := signInAssignmentTokenHome(t, true)
	a := FileSignInAssignment(dataDir)
	if a == "" {
		t.Fatal("a data directory with a token file needs the assignment")
	}
	for _, c := range []struct{ preset, want string }{{"unset " + FileSignInEnv, "1"}, {FileSignInEnv + "=0", "0"}, {FileSignInEnv + "=", ""}} {
		out, err := exec.Command("/bin/sh", "-c", c.preset+"; export "+a+"; printf %s \"$"+FileSignInEnv+"\"").Output()
		if err != nil {
			t.Fatal(err)
		}
		if string(out) != c.want {
			t.Errorf("%s: got %q, want %q", c.preset, out, c.want)
		}
	}
	_, without := signInAssignmentTokenHome(t, false)
	if a := FileSignInAssignment(without); a != "" {
		t.Errorf("without a token file: %q, want none", a)
	}
}
