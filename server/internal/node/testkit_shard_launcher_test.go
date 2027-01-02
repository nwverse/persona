package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/machineops/launchers"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// Universal launcher helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

// probedLaunchers answers the launcher probe for these names (agent by name) for the test's length.
func probedLaunchers(t *testing.T, agents map[string]string) {
	t.Helper()
	for name, agent := range agents {
		mprobe.DefaultLauncherCache.ForTestSet(name, time.Now(), &proto.LauncherDetail{Agent: agent})
	}
	t.Cleanup(func() {
		for name := range agents {
			mprobe.DefaultLauncherCache.ForTestSet(name, time.Time{}, nil)
		}
	})
}

// withLauncherSettings is the launcher list's --settings for the test, put back after it.
func withLauncherSettings(t *testing.T, settings map[string]string) {
	t.Helper()
	useTestDiscovery(t)
	tkSetDiscoverySettings(settings)
	tkSetDiscoveryLoaded(true)
}

func byName(list []proto.Launcher) map[string]proto.Launcher {
	m := map[string]proto.Launcher{}
	for _, l := range list {
		m[l.Name] = l
	}
	return m
}

// asNode runs script the way the node does (loginShell: `zsh -ic`), with defs as the ~/.zshrc it sources first
// (aliases only expand in a script parsed after they were defined), in a minimal environment: nothing of the test
// runner's leaks into the output, nor what is installed on this machine.
func asNode(t *testing.T, defs, script string) string {
	t.Helper()
	dir := t.TempDir()
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("no zsh")
	}
	if err := os.WriteFile(filepath.Join(dir, ".zshrc"), []byte(defs), 0o600); err != nil {
		t.Fatal(err)
	}
	script = strings.ReplaceAll(script, fixedBins, "")
	cmd := exec.CommandContext(context.Background(), zsh, "-ic", script)
	cmd.Env = []string{"HOME=" + dir, "ZDOTDIR=" + dir, "PATH=/usr/bin:/bin", "USER=tester", "TERM=dumb"}
	out, err := cmd.Output()
	if err != nil && len(out) == 0 {
		t.Fatalf("zsh: %v", err)
	}
	return string(out)
}

// The production constructor seeds the tool path before launching a process.
// Fixtures that install a private CLI supply the same path to the launcher.
func installTestToolPath(t *testing.T, path string) {
	t.Helper()
	t.Setenv("PATH", path)
	previous := workspace.NodePath
	workspace.NodePath = &workspace.ToolPath{}
	workspace.NodePath.Reset(path)
	t.Cleanup(func() { workspace.NodePath = previous })
}

func saveAndRestoreNodeLauncherState(t *testing.T) {
	t.Helper()
	origPath := os.Getenv("PATH")
	workspace.NodePath.Reset(origPath)

	useTestDiscovery(t)
	oldShell := localShell
	localShell = launchers.NewShell(launcherShellOutput, launchers.ProbeTimeout)
	t.Cleanup(func() {
		localShell = oldShell
		_ = os.Setenv("PATH", origPath)
		workspace.NodePath = &workspace.ToolPath{}
	})
}

// emptyLauncherCache starts the test with no launcher list read yet; the cache comes back after it.
func emptyLauncherCache(t *testing.T) {
	t.Helper()
	saveAndRestoreNodeLauncherState(t)
	tkSetDiscoveryLoaded(false)
	tkSetDiscoveryList(nil)
}

func confirmedMissingFlag(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != codeNotFound || len(re.Data) == 0 {
		return false
	}
	var data struct {
		ConfirmedMissing bool `json:"confirmed_missing"`
	}
	return json.Unmarshal(re.Data, &data) == nil && data.ConfirmedMissing
}

// knownProbes keeps a start from running a login shell to look at launchers it does not know (codexFunctionLauncher).
func knownProbes(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		mprobe.DefaultLauncherCache.ForTestSet(name, time.Now(), &proto.LauncherDetail{Agent: "claude"})
	}
	t.Cleanup(func() {
		for _, name := range names {
			mprobe.DefaultLauncherCache.ForTestSet(name, time.Time{}, nil)
		}
	})
}

// withLoginShellConfigDir makes the login shell answer dir as its $CLAUDE_CONFIG_DIR ("" for none; ok false: the
// shell did not answer), without running one.
func withLoginShellConfigDir(t *testing.T, dir string, ok bool) {
	t.Helper()
	old := loginShellConfigDir
	loginShellConfigDir = func(context.Context) (string, bool) { return dir, ok }
	t.Cleanup(func() { loginShellConfigDir = old })
}

func writeScript(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	fakeexe.WriteMode(t, path, body, mode)
}

// withScripts is the launcher list's wrapper scripts for the test, put back after it.
func withScripts(t *testing.T, scripts map[string]string) {
	t.Helper()
	useTestDiscovery(t)
	tkSetDiscoveryScripts(scripts)
	tkSetDiscoveryLoaded(true)
}

// setManagedEntries replaces the managed catalog from a map keyed by launcher name.
func setManagedEntries(n *Node, e map[string]proto.ManagedLauncher) {
	list := make([]proto.ManagedLauncher, 0, len(e))
	for _, v := range e {
		list = append(list, v)
	}
	n.setManaged(list)
}

// hideMachineAgents isolates system, NVM and fnm directories so only the fixture CLIs are found.
func hideMachineAgents(t *testing.T) {
	t.Helper()
	t.Setenv("NVM_DIR", "")
	t.Setenv("FNM_DIR", "")
	t.Setenv("XDG_DATA_HOME", "")
	oldPrograms := agentPrograms
	systemDirs, distroDir := agentSystemDirs, distroNodeDir
	agentSystemDirs, distroNodeDir = []string{t.TempDir()}, t.TempDir()
	agentPrograms = launchers.NewPrograms(agentSystemDirs, distroNodeDir)
	t.Cleanup(func() { agentPrograms = oldPrograms; agentSystemDirs, distroNodeDir = systemDirs, distroDir })
}

// switchNode is a node with Claude session sidA in herdr pane w1:p1 with status (Persona started it on plain claude in
// ~/proj, its transcript in ~/.claude: finishedTurn when transcript is nil), the managed launchers work (a gateway
// running Claude Code on its own model), bare (one that names no model), cx (Codex) and elsewhere (another Claude
// profile), no shell launchers, a login shell with no $CLAUDE_CONFIG_DIR and an empty input box on the pane. persisted
// collects what the record writes through.
func switchNode(t *testing.T, status string, transcript func(cwd string) []string) (n *Node, f *fakeHerdr, home, cwd string, persisted func() []recordtest.Row) {
	t.Helper()
	n, f, home = herdrNode(t)
	withLoginShellConfigDir(t, "", true)
	withShellLaunchers(t)
	cwd = mkdir(t, filepath.Join(home, "proj"))
	if transcript == nil {
		transcript = finishedTurn
	}
	writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour), transcript(cwd)...)
	persisted = recordtest.Saves(n.state, sidA)
	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: cwd, StartedAt: time.Now().Add(-2 * time.Hour).UTC()})
	knownProbes(t, "work", "bare", "elsewhere")
	n.setManaged([]proto.ManagedLauncher{
		{Name: "work", BaseURL: "https://gateway.example.com", Model: "glm-5"},
		{Name: "bare", BaseURL: "https://bare.example.com"},
		{Name: "cx", Agent: "codex", BaseURL: "https://codex.example.com"},
		{Name: "elsewhere", BaseURL: "https://gateway.example.com", Model: "glm-5", Env: "CLAUDE_CONFIG_DIR=" + filepath.Join(home, ".claude-work")},
	})
	f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(sidA, status, "w1:p1", "w1:t1", "w1", cwd, "")}, nil))
	f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"foreground_processes": []any{
		map[string]any{"pid": 1, "name": "zsh", "argv0": "-zsh"}}}})
	f.setScreens("w1:p1", screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi"))
	listSessions(t, n)
	// Persona started it: the refresh gives herdr its resume command in the background, once (backfillResume).
	waitCalls(t, f, "pane.report_agent_session", 1)
	f.reset()
	return n, f, home, cwd, persisted
}

// pick is POST …/modes with params for sidA.
func pick(t *testing.T, n *Node, params map[string]any) error {
	t.Helper()
	p := map[string]any{"session_id": sidA}
	for k, v := range params {
		p[k] = v
	}
	_, err := request(t, n, "session.modes", p)
	return err
}

// tell is the user's message from the chat (apply_switch) to sidA; others false is any other sender's.
func tell(t *testing.T, n *Node, text string, user bool) error {
	t.Helper()
	p := map[string]any{"session_id": sidA, "text": text}
	if user {
		p["apply_switch"] = true
	}
	_, err := request(t, n, "session.send", p)
	return err
}

// tellNow is the assistant's message to sidA with switch_now (apply_switch left out: switch_now implies it).
func tellNow(t *testing.T, n *Node, id, text string) error {
	t.Helper()
	_, err := request(t, n, "session.send", map[string]any{"session_id": id, "text": text, "switch_now": true})
	return err
}

func excludesOf(s map[string]any) []string {
	var out []string
	list, _ := s["claudeMdExcludes"].([]any)
	for _, v := range list {
		f, _ := v.(string)
		out = append(out, f)
	}
	return out
}

// homeSpellings is home as written and, when it differs, as its symlinks resolve (t.TempDir is below one on macOS).
func homeSpellings(t *testing.T, home string) []string {
	t.Helper()
	real, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	if real != home {
		return []string{home, real}
	}
	return []string{home}
}

func (h *fakeHub) ackCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.acks)
}

func readSettings(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func scopedTestNode(t *testing.T) *Node {
	t.Helper()
	n, home := testNode(t)
	n.dir = filepath.Join(home, "work-node")
	n.logger = log.New(io.Discard, "", 0)
	n.transcriptMetaCache.ClearMetaAndScans()
	scope := filepath.Join(n.dir, "assistant-m-work")
	claude, codex := filepath.Join(n.dir, "claude"), filepath.Join(n.dir, "codex")
	for _, p := range []string{scope, claude, codex} {
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PERSONA_HOME", n.dir)
	t.Setenv("PERSONA_NODE_SESSION_DIR", scope)
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	t.Setenv("CODEX_HOME", codex)
	var err error
	n.sessionScope, err = readNodeSessionScope(home, n.dir)
	if err != nil {
		t.Fatal(err)
	}
	n.claudeDirs = newTestClaudeDirs(n)
	resetCodexPool(n)
	n.codexPool.Configure(proto.CodexConfig{})
	setFatalClaudeScan(n, t)
	setProcesses(n, func() []codexdiscovery.Process { t.Fatal("scoped node scanned the user's Codex processes"); return nil })
	return n
}
