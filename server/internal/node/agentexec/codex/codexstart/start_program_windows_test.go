package codexstart

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// npm's codex.cmd is never run with a message (cmd.exe would read it as commands): codex-start runs the codex.exe it
// starts, with the variables its codex.js sets. Another batch file is refused with a message and run without one.
func TestCodexStartProgramSkipsNpmsBatchShim(t *testing.T) {
	prefix := t.TempDir()
	shim := filepath.Join(prefix, "codex.cmd")
	pkg := filepath.Join(prefix, "node_modules", "@openai", "codex")
	exe := filepath.Join(pkg, "node_modules", "@openai", "codex-win32-x64", "vendor", "x86_64-pc-windows-msvc", "bin", "codex.exe")
	for _, p := range []string{shim, filepath.Join(pkg, "bin", "codex.js"), exe} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	path, env, err := StartProgram(shim, true, []string{"A=1", "CODEX_MANAGED_BY_BUN=1"})
	if err != nil || path != exe {
		t.Fatalf("ran %q (%v), want %q", path, err, exe)
	}
	if !slices.Contains(env, "A=1") || slices.Contains(env, "CODEX_MANAGED_BY_BUN=1") || !slices.Contains(env, "CODEX_MANAGED_BY_NPM=1") ||
		!slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "CODEX_MANAGED_PACKAGE_ROOT=") }) {
		t.Fatalf("env = %v", env)
	}
	other := filepath.Join(t.TempDir(), "cx.bat")
	if err := os.WriteFile(other, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := StartProgram(other, true, nil); err == nil {
		t.Fatal("a batch file was given the message")
	}
	if path, _, err := StartProgram(other, false, nil); err != nil || path != other {
		t.Fatalf("without a message: %q %v", path, err)
	}
	if path, _, err := StartProgram(exe, true, nil); err != nil || path != exe {
		t.Fatalf("an exe: %q %v", path, err)
	}
}
