package readonlycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDispatchReadScope(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	alias := filepath.Join(base, "alias")
	for _, dir := range []string{root, filepath.Join(base, "shared")} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"source.go", ".env"} {
			if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for link, target := range map[string]string{alias: root, filepath.Join(root, "hidden"): filepath.Join(base, "shared", ".env"), filepath.Join(root, "loop"): "loop"} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	check := func(cwd, cmd string, dispatch, card bool) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if got := SafeForDispatch(raw, cwd); got != dispatch {
			t.Errorf("dispatch %q = %v", cmd, got)
		}
		if got := Safe(raw, cwd); got != card {
			t.Errorf("card %q = %v", cmd, got)
		}
	}
	check(root, "cat source.go", true, true)
	check(alias, "cat '"+root+"/source.go'", true, false)
	check(root, "cat '"+alias+"/source.go'", true, false)
	for _, dir := range []string{filepath.Join(base, "shared"), "../shared"} {
		for _, cmd := range []string{"ls -la 'DIR'", "grep -rn needle 'DIR'", "rg -n needle 'DIR'", "rg --files 'DIR'", "find 'DIR' -maxdepth 2 -type f -name '*.go' -print", "cat 'DIR/source.go' | head -n 2"} {
			check(root, strings.ReplaceAll(cmd, "DIR", dir), true, false)
		}
		check(root, "git -C '"+dir+"' status", false, false)
		check(root, "cat '"+dir+"/.env'", false, false)
	}
	for _, arg := range []string{"hidden", "loop", "../shared/.env"} {
		raw, _ := json.Marshal(map[string]string{"command": "cat " + arg})
		if SafeForDispatch(raw, root) {
			t.Errorf("allowed %q", arg)
		}
	}
}
