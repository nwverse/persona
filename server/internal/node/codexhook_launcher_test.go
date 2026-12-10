package node

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCodexHookCommandStableAcrossDeploymentsAndHomeSpellings(t *testing.T) {
	home, real := linkedHome(t)
	t.Setenv("HOME", home)
	oldAccountHome := codexHookAccountHome
	codexHookAccountHome = func() string { return real }
	t.Cleanup(func() { codexHookAccountHome = oldAccountHome })
	dir := filepath.Join(real, ".persona")
	visibleDir := filepath.Join(home, ".persona")
	binA := writeProgram(t, filepath.Join(dir, "bin", ".deploy-local-aaaaaaaaaaaa.aaaaaa", "personad"))
	binB := writeProgram(t, filepath.Join(dir, "bin", ".deploy-local-bbbbbbbbbbbb.bbbbbb", "personad"))

	commandA, err := codexHookCommandLine(real, dir, binA)
	if err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(visibleDir, "bin", codexHookLauncherName())
	launcherBefore, err := os.ReadFile(launcher)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Unix(1_700_000_000, 0)
	if err := os.Chtimes(launcher, old, old); err != nil {
		t.Fatal(err)
	}

	commandB, err := codexHookCommandLine(home, visibleDir, homeSpelling(binB, home))
	if err != nil {
		t.Fatal(err)
	}
	if commandA != commandB {
		t.Fatalf("command changed with the deployment/home spelling:\nA: %s\nB: %s", commandA, commandB)
	}
	if strings.Contains(commandA, real) || !strings.Contains(commandA, launcher) || !strings.Contains(commandA, visibleDir) {
		t.Fatalf("command does not use the stable visible paths: %s (real %q)", commandA, real)
	}
	launcherAfter, err := os.ReadFile(launcher)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(launcherBefore, launcherAfter) {
		t.Fatal("launcher content changed between deployments")
	}
	if st, err := os.Stat(launcher); err != nil || !st.ModTime().Equal(old) {
		t.Fatalf("unchanged launcher was rewritten: %v, %v", st, err)
	}
	target := filepath.Join(visibleDir, "bin", codexHookTargetName)
	targetBody, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(string(targetBody)), homeSpelling(binB, home); got != want {
		t.Fatalf("target = %q, want %q", got, want)
	}

	path := filepath.Join(t.TempDir(), "hooks.json")
	changed, err := installCodexHooks(path, commandA)
	if err != nil || !changed {
		t.Fatalf("first install = %v, %v", changed, err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if count := bytes.Count(before, []byte(commandA)); count != len(codexHookEvents) {
		t.Fatalf("stable command appears %d times, want %d: %s", count, len(codexHookEvents), before)
	}
	if bytes.Contains(before, []byte("trusted_hash")) {
		t.Fatal("Persona wrote trusted_hash into hooks.json")
	}
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}

	changed, err = installCodexHooks(path, commandB)
	if err != nil || changed {
		t.Fatalf("deployment B install = %v, %v; a semantically identical file must not be rewritten", changed, err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("hooks.json bytes changed across deployments:\nbefore: %s\nafter: %s", before, after)
	}
	if st, err := os.Stat(path); err != nil || !st.ModTime().Equal(old) {
		t.Fatalf("hooks.json was rewritten on a no-op install: %v, %v", st, err)
	}
	backups, err := filepath.Glob(path + ".persona-bak-*")
	if err != nil || len(backups) != 0 {
		t.Fatalf("no-op install left backups %v (err %v)", backups, err)
	}
}

func TestCodexHookCommandPrefersInstalledNodeBinary(t *testing.T) {
	dir := t.TempDir()
	configured := writeProgram(t, filepath.Join(dir, "bin", ".deploy-local-aaaaaaaaaaaa.aaaaaa", "personad"))
	installed := writeProgram(t, filepath.Join(dir, "bin", "persona-node"+programExeSuffix()))
	if _, err := codexHookCommandLine(dir, dir, configured); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(dir, "bin", codexHookTargetName))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(string(body)), installed; got != want {
		t.Fatalf("target = %q, want installed node %q", got, want)
	}
}

func TestCodexHookVisiblePathBeforeDataDirExists(t *testing.T) {
	home, real := linkedHome(t)
	dir := filepath.Join(real, ".persona")
	if got, want := codexHookVisiblePath(dir, home), filepath.Join(home, ".persona"); got != want {
		t.Fatalf("missing data dir = %q, want %q", got, want)
	}
	outside := filepath.Join(t.TempDir(), "personad")
	if got := codexHookVisiblePath(outside, home); got != outside {
		t.Fatalf("outside-home executable moved: %q -> %q", outside, got)
	}
}

func TestCodexHookLauncherForwardsArguments(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell test; the Windows batch path is covered by command generation tests")
	}
	dir := filepath.Join(t.TempDir(), "home with spaces")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	received := filepath.Join(t.TempDir(), "received args")
	bin := filepath.Join(dir, "bin", "personad")
	if err := os.MkdirAll(filepath.Dir(bin), 0o700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + shellQuote(received) + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	command, err := codexHookCommandLine(dir, dir, bin)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", command)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("launcher failed: %v\n%s", err, output)
	}
	body, err := os.ReadFile(received)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(body)), "\n")
	wantDir := codexHookVisiblePath(dir, codexHookPreferredHome(dir))
	want := []string{CodexHookCommand, "--persona-home", wantDir}
	if len(got) != len(want) {
		t.Fatalf("forwarded args = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("forwarded args = %q, want %q", got, want)
		}
	}
}

func TestCodexHookLauncherRecognizedAsPersonaHandler(t *testing.T) {
	raw, err := json.Marshal(map[string]any{
		"type": "command", "command": `exec '/home/u/.persona/bin/` + codexHookLauncherName() + `' codex-hook --persona-home '/home/u/.persona'`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !personaCodexHook(raw) {
		t.Fatalf("new launcher is not recognized as a Persona hook: %s", raw)
	}
}
