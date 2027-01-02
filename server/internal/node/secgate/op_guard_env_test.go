package secgate_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/osproc"
)

func writeScript(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// TestOpGuardCoversPythonWhichAbsolutePathAndPathReorder proves the two-layer defense catches:
//  1. Indirect invocation via Python `shutil.which("op")` (hits the shim and is refused);
//  2. Direct absolute path `/path/to/real/op` (inherits OP_BIOMETRIC_UNLOCK_ENABLED=false + isolated OP_CONFIG_DIR);
//  3. Interactive shell rc files reordering PATH (environment layer stays inherited, and codexstart.NativeStartScript
//     restores both env vars and PATH ordering).
func TestOpGuardCoversPythonWhichAbsolutePathAndPathReorder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell and python3 test")
	}
	nodeDir := t.TempDir()
	realBin := t.TempDir()
	realOp := filepath.Join(realBin, "op")
	writeScript(t, realOp, "#!/bin/sh\n"+`
printf 'REAL_OP|BIO=%s|CFG=%s\n' "${OP_BIOMETRIC_UNLOCK_ENABLED-unset}" "${OP_CONFIG_DIR-unset}"
exit 0
`)
	env := secgate.WithOpGuardEnv([]string{"HOME=" + t.TempDir(), "PATH=" + realBin + ":/usr/bin:/bin"}, nodeDir)

	// 1. Direct absolute path call bypasses PATH shim, but inherits the process environment guard.
	absCmd := exec.Command(realOp, "vault", "list")
	absCmd.Env = env
	absOut, err := absCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("absolute op run failed: %v (%s)", err, absOut)
	}
	wantAbs := "REAL_OP|BIO=false|CFG=" + secgate.OpGuardConfigDir(nodeDir)
	if strings.TrimSpace(string(absOut)) != wantAbs {
		t.Fatalf("absolute op env = %q, want %q", strings.TrimSpace(string(absOut)), wantAbs)
	}

	// 2. Python script using shutil.which('op') resolves the shim and is refused.
	if py, err := exec.LookPath("python3"); err == nil {
		pyCmd := exec.Command(py, "-c", `
import shutil, subprocess, sys
p = shutil.which("op")
print("WHICH=" + str(p))
r = subprocess.run([p, "item", "list"], capture_output=True, text=True)
print("RC=" + str(r.returncode))
print(r.stderr)
`)
		pyCmd.Env = env
		pyOut, err := pyCmd.CombinedOutput()
		if err != nil {
			t.Fatalf("python test script failed: %v\n%s", err, pyOut)
		}
		text := string(pyOut)
		if !strings.Contains(text, "WHICH="+secgate.OpGuardShimPath(nodeDir)) || !strings.Contains(text, "RC=1") || !strings.Contains(text, "onepassword_search") {
			t.Fatalf("python shutil.which('op') did not hit shim:\n%s", text)
		}
	}

	// 3. codexstart.NativeStartScript restores guard env and shim PATH even after rc file overwrites both.
	if bash, err := exec.LookPath("bash"); err == nil {
		home := t.TempDir()
		writeScript(t, filepath.Join(home, ".bashrc"),
			"export PATH="+osproc.ShellQuote(realBin+":/usr/bin:/bin")+"\nexport OP_BIOMETRIC_UNLOCK_ENABLED=true\nexport OP_CONFIG_DIR=/tmp/user-op\n")
		cwd := t.TempDir()
		explicit := append(secgate.OpGuardEnvList(nodeDir), secgate.OpGuardBinCarrierEnv+"="+secgate.OpGuardBinDir(nodeDir))
		carriers, extraEnv := codexstart.ShellEnvCarriers(explicit)
		probeBin := filepath.Join(t.TempDir(), "probe-codex")
		writeScript(t, probeBin, "#!/bin/sh\n"+`printf 'WHICH=%s|BIO=%s|CFG=%s\n' "$(command -v op)" "${OP_BIOMETRIC_UNLOCK_ENABLED-unset}" "${OP_CONFIG_DIR-unset}"`)
		args := append([]string{"-ic", codexstart.NativeStartScript(secgate.OpGuardShellRestorePathSnippet), "persona-codex-start", cwd}, carriers...)
		args = append(args, probeBin)
		cmd := exec.Command(bash, args...)
		cmd.Env = append(secgate.WithOpGuardEnv([]string{"HOME=" + home, "PATH=" + realBin + ":/usr/bin:/bin"}, nodeDir), extraEnv...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("codexstart.NativeStartScript failed: %v\n%s", err, out)
		}
		text := string(out)
		if !strings.Contains(text, "WHICH="+secgate.OpGuardShimPath(nodeDir)) ||
			!strings.Contains(text, "BIO=false") ||
			!strings.Contains(text, "CFG="+secgate.OpGuardConfigDir(nodeDir)) {
			t.Fatalf("codexstart.NativeStartScript did not restore op guard after rc:\n%s", text)
		}
	}
}

// The guard replaces what env had of its variables and puts the shim first on the PATH a process would see: env's
// first one, else this process's.
func TestWithOpGuardEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the guard is off on Windows")
	}
	t.Setenv("PATH", "/own/bin")
	dir := t.TempDir()
	shim := secgate.OpGuardBinDir(dir)
	guard := []string{"OP_BIOMETRIC_UNLOCK_ENABLED=false", "OP_CONFIG_DIR=" + secgate.OpGuardConfigDir(dir)}
	for _, c := range []struct {
		env, kept []string
		path      string
	}{
		{[]string{"A=1", "PATH=/a:/b", "B=x=y", "PATH=/late"}, []string{"A=1", "B=x=y"}, "/a:/b"},
		{[]string{"OP_CONFIG_DIR=/mine", "OP_CONFIG_DIRECTORY=/kept", "OP_BIOMETRIC_UNLOCK_ENABLED=true", "PATH=/a:" + shim}, []string{"OP_CONFIG_DIRECTORY=/kept"}, "/a"},
		{[]string{"PATH="}, nil, "/own/bin"},
		{nil, nil, "/own/bin"},
	} {
		want := append(append(slices.Clone(c.kept), guard...), "PATH="+shim+":"+c.path)
		if got := secgate.WithOpGuardEnv(c.env, dir); !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", c.env, got, want)
		}
	}
	if err := secgate.SetOpGuardAllowed(dir, true); err != nil {
		t.Fatal(err)
	}
	if env := []string{"PATH=/a"}; !slices.Equal(secgate.WithOpGuardEnv(env, dir), env) {
		t.Error("the owner turned the guard off, and the environment still carries it")
	}
}
