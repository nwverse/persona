package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLinuxSiblingInitAndFallback(t *testing.T) {
	dir := t.TempDir()
	self := filepath.Join(dir, "personad")
	init := filepath.Join(dir, "persona-sandbox-init")
	plan := Plan{Self: self, Command: self, Args: []string{"fixture"}, Data: "/data", Run: "/run/guest", ProxySocket: "/run/guest/proxy", OOMScoreAdj: 500}
	check := func(want, inside string) {
		t.Helper()
		name, args, _ := Linux("/bin/bwrap", plan)
		line := strings.Join(args, " ")
		if name != want || !strings.HasPrefix(line, RunCommand+" --oom-score-adj 500 -- /bin/bwrap ") ||
			!strings.Contains(line, "--ro-bind "+self+" "+SelfPath) ||
			!strings.Contains(line, "-- "+inside+" "+RunCommand+" --proxy-socket") ||
			!slices.Equal(args[len(args)-2:], []string{SelfPath, "fixture"}) {
			t.Fatalf("unexpected guest launch: %s %s", name, line)
		}
		strict := plan
		strict.Scope, strict.Strict = true, true
		_, args, _ = Linux("/bin/bwrap", strict)
		line = strings.Join(args, " ")
		if !strings.Contains(line, want+" "+RunCommand+" --oom-score-adj 500 -- "+want+" "+RunCommand+" --resource-check") {
			t.Fatalf("unexpected strict launch: %s", line)
		}
		mount := strings.Index(line, "--ro-bind "+want+" "+inside)
		if mount < 0 || mount > strings.Index(line, "--remount-ro") {
			t.Fatalf("init must be bound before sealing the root: %s", line)
		}
	}
	check(self, SelfPath)
	if err := os.WriteFile(init, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	check(self, SelfPath)
	if err := os.Chmod(init, 0700); err != nil {
		t.Fatal(err)
	}
	check(init, "/run/persona/persona-sandbox-init")
	if err := os.Remove(init); err != nil {
		t.Fatal(err)
	}
	check(self, SelfPath)
}
