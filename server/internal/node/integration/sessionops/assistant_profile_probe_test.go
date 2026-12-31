package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

func settleFileAt(t *testing.T, path string, ago time.Duration) {
	t.Helper()
	when := time.Now().Add(-ago)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

func writeProfileLauncherRC(t *testing.T, home, profile string) string {
	t.Helper()
	runs := filepath.Join(home, "work-runs")
	rc := `work() { printf 'run\n' >> '` + runs + `'; CLAUDE_CONFIG_DIR='` + profile + `' command claude "$@"; }` + "\n"
	for _, name := range []string{".zshrc", ".bashrc"} {
		p := filepath.Join(home, name)
		if err := os.WriteFile(p, []byte(rc), 0o600); err != nil {
			t.Fatal(err)
		}
		settleFileAt(t, p, time.Hour)
	}
	return runs
}

func countLauncherRuns(runs string) int {
	b, _ := os.ReadFile(runs)
	return strings.Count(string(b), "run\n")
}

// TestNewProfilePreflightSkipsAReusedWarmSpare verifies that a warm spare adopted by assistant.send skips
// auth-status preflight even when auth status reports signed out.
func TestNewProfilePreflightSkipsAReusedWarmSpare(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	home := os.Getenv("HOME")
	authRan := filepath.Join(home, "auth-ran")
	script := `#!/bin/sh
case " $* " in
  *" auth status "*)
    touch '` + authRan + `'
    echo '{"loggedIn": false}'
    exit 1 ;;
  *" --version "*)
    echo '2.1.308 (Claude Code)'
    exit 0 ;;
  *" --no-session-persistence "*)
    exit 1 ;;
esac
echo '{"type":"system","subtype":"init"}'
while IFS= read -r line; do
  case "$line" in
    *'"type":"control_request"'*)
      rid=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{}}}\n' "$rid" ;;
    *'"type":"user"'*) echo '{"type":"result","subtype":"success"}' ;;
  esac
done
`
	installStartClaude(t, script)
	cwd := startAssistantDir()
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	if res := n.call("assistant.warm", map[string]any{"launcher": "claude", "cwd": cwd, "model_fingerprint": "spare-preflight-test"}); res.result == "" {
		t.Fatalf("assistant.warm failed: %+v", res)
	}
	if _, err := os.Stat(authRan); !os.IsNotExist(err) {
		_ = os.Remove(authRan)
	}
	send := n.call("assistant.send", map[string]any{
		"launcher":          "claude",
		"cwd":               cwd,
		"text":              "hello",
		"permission_mode":   "default",
		"model_fingerprint": "spare-preflight-test",
	})
	if send.result == "" {
		t.Fatalf("reused warm spare was refused: %+v", send)
	}
	if _, err := os.Stat(authRan); !os.IsNotExist(err) {
		t.Fatal("a reused warm spare was preflighted")
	}
}

// TestAssistantProfileProbeReuseEditAndColdStart exercises kept launcher probes through the RPC boundary:
// follow-up messages reuse the probe, launcher edits invalidate immediately, and cold starts run the launcher once.
func TestAssistantProfileProbeReuseEditAndColdStart(t *testing.T) {
	n := startNode(t, nil)
	n.configure()
	home := os.Getenv("HOME")
	startBashOnlyPATH(t)
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	fakeexe.WriteMode(t, filepath.Join(bin, "claude"), startClaudeScript, 0o700)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	for _, k := range nodeassistant.ClaudeModelVars() {
		t.Setenv(k, "")
	}
	profile := t.TempDir()
	runs := writeProfileLauncherRC(t, home, profile)
	cwd := startAssistantDir()
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	res := n.call("assistant.send", map[string]any{
		"launcher":          "work",
		"cwd":               cwd,
		"text":              "hello",
		"model_fingerprint": "probe-test",
	})
	if res.result == "" {
		t.Fatalf("assistant.send failed: %+v", res)
	}
	var sent struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(res.result), &sent); err != nil || sent.SessionID == "" {
		t.Fatalf("send decode: %s (%v)", res.result, err)
	}
	n.until("first turn done", func() bool { return startUserWrites(t) >= 1 })

	before := countLauncherRuns(runs)
	for _, text := range []string{"again", "and again"} {
		if r := n.call("session.send", map[string]any{"session_id": sent.SessionID, "text": text}); r.result == "" {
			t.Fatalf("session.send %q failed: %+v", text, r)
		}
	}
	if got := countLauncherRuns(runs) - before; got != 0 {
		t.Fatalf("two follow-up messages ran the launcher %d times; want 0", got)
	}

	// Editing the launcher to point at another profile is detected immediately on the next message.
	otherProfile := t.TempDir()
	writeProfileLauncherRC(t, home, otherProfile)
	for _, name := range []string{".zshrc", ".bashrc"} {
		settleFileAt(t, filepath.Join(home, name), 2*time.Hour)
	}
	edited := n.call("session.send", map[string]any{"session_id": sent.SessionID, "text": "after edit"})
	if edited.result != "" || !strings.Contains(edited.message, "conflicts with the launcher's own profile") {
		t.Fatalf("launcher moved to another profile was not refused: %+v", edited)
	}

	// Restoring the original profile lets messages proceed again.
	writeProfileLauncherRC(t, home, profile)
	for _, name := range []string{".zshrc", ".bashrc"} {
		settleFileAt(t, filepath.Join(home, name), 3*time.Hour)
	}
	if restored := n.call("session.send", map[string]any{"session_id": sent.SessionID, "text": "back"}); restored.result == "" {
		t.Fatalf("restored profile was refused: %+v", restored)
	}

	// Closing the process and sending again runs the launcher only once (the cold start itself).
	n.ask("session.close", sent.SessionID, nil)
	n.until("assistant closed", func() bool { return !n.node.Assistants().Status(sent.SessionID).Alive })
	beforeCold := countLauncherRuns(runs)
	if cold := n.call("assistant.send", map[string]any{
		"session_id":        sent.SessionID,
		"launcher":          "work",
		"cwd":               cwd,
		"text":              "after a while",
		"model_fingerprint": "probe-test",
	}); cold.result == "" {
		t.Fatalf("cold restart failed: %+v", cold)
	}
	if got := countLauncherRuns(runs) - beforeCold; got != 1 {
		t.Fatalf("cold restart ran the launcher %d times; want 1", got)
	}
}
