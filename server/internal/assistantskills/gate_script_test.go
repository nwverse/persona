package assistantskills

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGateScriptSearchOrderAndSpaceFallback(t *testing.T) {
	cwd := t.TempDir()
	mainCwd := t.TempDir()
	userDir := t.TempDir()
	script := filepath.FromSlash("example/scripts/run.sh")

	write := func(root string) string {
		t.Helper()
		path := filepath.Join(root, script)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}

	if got := GateScript(cwd, mainCwd, userDir, script); got != "" {
		t.Fatalf("missing script = %q, want empty", got)
	}
	wantUser := write(userDir)
	if got := GateScript(cwd, mainCwd, userDir, script); got != wantUser {
		t.Fatalf("user script = %q, want %q", got, wantUser)
	}
	wantMain := write(filepath.Join(mainCwd, ".claude", "skills"))
	if got := GateScript(cwd, mainCwd, userDir, script); got != wantUser {
		t.Fatalf("main fallback changed precedence: got %q, want %q", got, wantUser)
	}
	wantRuntime := write(filepath.Join(cwd, ".agents", "skills"))
	if got := GateScript(cwd, mainCwd, userDir, script); got != wantRuntime {
		t.Fatalf("runtime script = %q, want %q", got, wantRuntime)
	}
	if err := os.RemoveAll(userDir); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(cwd, ".agents")); err != nil {
		t.Fatal(err)
	}
	if got := GateScript(cwd, mainCwd, userDir, script); got != wantMain {
		t.Fatalf("main assistant fallback = %q, want %q", got, wantMain)
	}
	if got := GateScript(cwd, mainCwd, userDir, "../outside.sh"); got != "" {
		t.Fatalf("escaping script = %q, want empty", got)
	}
	if got := GateScript(cwd, mainCwd, userDir, "/absolute.sh"); got != "" {
		t.Fatalf("absolute script = %q, want empty", got)
	}
}
