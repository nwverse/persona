package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// legacyProfileShell writes a ~/.zshrc that exports CLAUDE_CONFIG_DIR=profile, counts every shell that reads it in the
// first file it returns, and sleeps a long while once the second file exists: a login shell on a busy computer.
func legacyProfileShell(t *testing.T, home, profile string) (runs, slow string) {
	t.Helper()
	runs, slow = filepath.Join(home, "shell-runs"), filepath.Join(home, "shell-slow")
	rc := filepath.Join(home, ".zshrc")
	writeFile(t, rc, "print -r -- run >> "+shellQuote(runs)+"\n[[ -e "+shellQuote(slow)+" ]] && sleep 30\nexport CLAUDE_CONFIG_DIR="+
		shellQuote(profile)+"\n")
	settleFile(t, rc)
	if claude, err := exec.LookPath("claude"); err == nil {
		settleFile(t, claude) // the test's fake claude, part of the launcher probe's stamp
	}
	return runs, slow
}

// Every scheduled task's new conversation asks for the legacy profile. Its login shell's CLAUDE_CONFIG_DIR comes from
// the kept shell probe the start's other checks read and keep fresh: the start runs no login shell of its own, so a
// shell that has become slow (a deployment restarting processes, a busy computer) does not hold it (#34479).
func TestLegacyProfileReadsTheKeptShellProbe(t *testing.T) {
	f := cliTest(t)
	n := f.n
	n.home = os.Getenv("HOME")
	profile := t.TempDir()
	runs, slow := legacyProfileShell(t, n.home, profile)
	ctx := context.Background()
	// The start's launcher check and the shell probe ran a moment ago (a message, the cache keepalive).
	if _, err := n.assistantLauncherProfile(ctx, "claude"); err != nil {
		t.Fatal(err)
	}
	if _, err := n.keptProbe(ctx, ""); err != nil {
		t.Fatal(err)
	}
	before := launcherRuns(t, runs)
	writeFile(t, slow, "")
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	got, err := n.legacyAssistantProfile(ctx, "claude")
	if err != nil {
		t.Fatalf("legacy profile with a slow login shell: %v", err)
	}
	if got != profile {
		t.Fatalf("legacy profile %q, want the login shell's %q", got, profile)
	}
	if ran := launcherRuns(t, runs) - before; ran != 0 {
		t.Fatalf("resolving the legacy profile ran %d login shells of its own; want none (it reads the kept probe)", ran)
	}
}

// When no probe is kept and the login shell outlasts the probe's bound, the start is refused before anything was
// spawned or written, and the refusal says so: a coded deadline, delivered:"none" and retryable, which the scheduler
// retries. A bare context deadline reads to the hub as an answer lost after the conversation may have started.
func TestLegacyProfileShellTimeoutIsAPreDeliveryRefusal(t *testing.T) {
	f := cliTest(t)
	n := f.n
	n.home = os.Getenv("HOME")
	_, slow := legacyProfileShell(t, n.home, t.TempDir())
	writeFile(t, slow, "")
	// The launcher's own probe is kept (it sets no profile); the login shell's environment is not.
	stamp, settled := shellStamp(n.home, "claude")
	if !settled {
		t.Fatal("startup files not settled")
	}
	key := keptProbeKey(n.home, "claude", nil)
	now := time.Now()
	profileProbes.Lock()
	profileProbes.got[key] = profileProbe{at: now, stamp: stamp, probe: Probe{Agent: "claude", Env: map[string]string{}}, used: now,
		home: n.home, launcher: "claude"}
	profileProbes.Unlock()
	t.Cleanup(func() {
		profileProbes.Lock()
		delete(profileProbes.got, key)
		profileProbes.Unlock()
	})
	old := launcherProbeTimeout
	launcherProbeTimeout = 300 * time.Millisecond
	t.Cleanup(func() { launcherProbeTimeout = old })

	_, err := n.legacyAssistantProfile(context.Background(), "claude")
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != devicewire.CodeDeadline {
		t.Fatalf("slow login shell: %v, want a coded %s refusal", err, devicewire.CodeDeadline)
	}
	var data struct {
		Delivered string `json:"delivered"`
		Retryable bool   `json:"retryable"`
	}
	if json.Unmarshal(re.Data, &data) != nil || data.Delivered != "none" || !data.Retryable {
		t.Fatalf("refusal data %s, want delivered none and retryable", re.Data)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("refusal %v does not match context.DeadlineExceeded for the node's own checks", err)
	}
}
