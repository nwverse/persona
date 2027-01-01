package node

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Every test here works in a temporary directory; none reads or writes the real home or claude config.

// A settings.json shaped like one with other tools' hooks in it: a synchronous PermissionRequest hook, async reporters,
// an env block, tabs for indent, keys in an order a map would not keep.
const otherToolsSettings = `{
	"theme": "dark",
	"env": {
		"CLAUDE_CODE_PLUGIN_DIRS": "/tmp/other-tool-plugin",
		"HTTPS_PROXY": "http://127.0.0.1:1"
	},
	"hooks": {
		"Stop": [
			{"hooks": [{"type": "command", "command": "other-tool report", "async": true}]}
		],
		"PermissionRequest": [
			{"matcher": "*", "hooks": [{"type": "command", "command": "other-tool approve && echo <ok>", "timeout": 10}]}
		]
	},
	"permissions": {"allow": ["Bash(ls:*)"]},
	"model": "opus"
}
`

func settingsBackups(t *testing.T, path string) []string {
	t.Helper()
	m, _ := filepath.Glob(path + ".persona-bak-*")
	return m
}

func readBack(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func jsonString(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// claudeDirsNotTemporary has claudePluginDirs take a test's config directory, which t.TempDir() puts under a temporary
// root (/tmp on Linux, /var/folders on macOS), as a user's profile: it leaves temporary ones out (#22142), and
// TestClaudePluginAutoAndSafeDirs checks which those are.
func claudeDirsNotTemporary(t *testing.T) {
	t.Helper()
	old := tempClaudeDir
	tempClaudeDir = func(string) bool { return false }
	t.Cleanup(func() { tempClaudeDir = old })
}

// node.configure is the only thing that starts an install, and only when the hub says claude_global_hooks.
func TestConfigureInstallsOnlyWhenAsked(t *testing.T) {
	claudeDirsNotTemporary(t)
	n, home := testNode(t)
	n.bin = "/opt/persona/personad"
	dir := filepath.Join(home, ".claude")
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(path, []byte(otherToolsSettings), 0o600); err != nil {
		t.Fatal(err)
	}

	configureNode(t, n, map[string]any{"botmux": false}) // an older hub, or a call about something else
	if string(readBack(t, path)) != otherToolsSettings {
		t.Fatal("a configure that said nothing of it touched settings.json")
	}
	configureNode(t, n, map[string]any{"claude_global_hooks": false}) // off, and nothing of ours there
	if string(readBack(t, path)) != otherToolsSettings || len(settingsBackups(t, path)) != 0 {
		t.Fatal("off rewrote a file with nothing of ours in it")
	}
	configureNode(t, n, map[string]any{"claude_global_hooks": true})
	if !strings.Contains(string(readBack(t, path)), "/opt/persona/personad hook --persona-global") {
		t.Fatal("on did not install")
	}
	configureNode(t, n, map[string]any{"claude_global_hooks": true}) // every hello
	if len(settingsBackups(t, path)) != 1 {
		t.Errorf("a second configure wrote again: %v", settingsBackups(t, path))
	}
	configureNode(t, n, map[string]any{"claude_global_hooks": false})
	if strings.Contains(string(readBack(t, path)), nodeclient.GlobalHookFlag) {
		t.Fatal("off did not remove")
	}
}

func TestConfigureDoesNotCreateAConfigDirectory(t *testing.T) {
	claudeDirsNotTemporary(t) // or the directory is left out as temporary, and nothing is tried
	n, home := testNode(t)
	n.bin = "/opt/persona/personad"
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	configureNode(t, n, map[string]any{"claude_global_hooks": true})
	if _, err := os.Stat(filepath.Join(home, ".claude")); err == nil {
		t.Error("created ~/.claude on a machine without claude")
	}
}

// hookEvents is a fake hub that records the hook.event notifications.
type hookEvents struct {
	mu  sync.Mutex
	got []map[string]any
}

// record is a manager's OnEvent that keeps the hook.event notifications.
func (h *hookEvents) record(event string, params json.RawMessage) {
	if event != "hook.event" {
		return
	}
	var p map[string]any
	_ = json.Unmarshal(params, &p)
	h.mu.Lock()
	h.got = append(h.got, p)
	h.mu.Unlock()
}

func (h *hookEvents) all() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]map[string]any(nil), h.got...)
}

func hookHub(t *testing.T, n *Node) *hookEvents {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	n.peer = rpc.New("n", n2hW)
	hub := rpc.New("h", h2nW)
	rec := &hookEvents{}
	hub.OnEvent = rec.record
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = n.peer.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = n2hW.Close(); _ = h2nW.Close() })
	return rec
}

func reportInput(event, sid, tool string) json.RawMessage {
	b, _ := json.Marshal(hookwire.Input{HookEventName: event, SessionID: wireids.SessionID(sid), ToolName: tool, Cwd: "/work/project", TranscriptPath: "/work/t.jsonl", Message: "m"})
	return b
}

const reportSession = "11111111-2222-3333-4444-555555555555"

func TestReportOnlyReportsAndNeverAsks(t *testing.T) {
	n, _ := testNode(t)
	rec := hookHub(t, n)

	for _, tc := range []struct{ event, tool string }{
		{"SessionStart", ""}, {"UserPromptSubmit", ""}, {"Stop", ""}, {"Notification", ""},
		{"PreToolUse", "AskUserQuestion"}, {"PostToolUse", "AskUserQuestion"},
		{"PreToolUse", "ExitPlanMode"}, {"PostToolUse", "ExitPlanMode"},
	} {
		// The tool calls here are the ones a blocking hook would answer (a question, a plan): reporting returns at once
		// with nothing for Claude Code to read, though no hub answers.
		done := make(chan any, 1)
		go func() {
			out, _ := n.hookRequest(context.Background(), sockRequest{Kind: "hook", Pane: "p_1", ReportOnly: true, Input: reportInput(tc.event, reportSession, tc.tool)}, nil, nil)
			done <- out
		}()
		select {
		case out := <-done:
			if out != nil {
				t.Errorf("%s/%s: output %v", tc.event, tc.tool, out)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s/%s: waited", tc.event, tc.tool)
		}
	}
	waitFor(t, "8 reports", func() bool { return len(rec.all()) == 8 })
	for _, e := range rec.all() {
		if e["report_only"] != true || e["session_id"] != reportSession {
			t.Errorf("event = %v", e)
		}
	}
	n.mu.Lock()
	path := n.localTranscripts.Paths().Path(reportSession)
	n.mu.Unlock()
	if path != "/work/t.jsonl" {
		t.Errorf("transcript path = %q", path)
	}
	if boundTo(n, "p_1") != "" {
		t.Error("a report-only hook bound a pane to the session")
	}
}

func TestReportOnlySkipsWhatPersonaAlreadyReports(t *testing.T) {
	n, _ := testNode(t)
	rec := hookHub(t, n)
	recordtest.Put(n.state, reportSession, recordtest.Row{Pane: "p_1", Launcher: "claude"}) // started by Persona: its plugin reports

	for _, tc := range []struct {
		name string
		req  sockRequest
	}{
		{"started by Persona", sockRequest{Pane: "p_1", ReportOnly: true, Input: reportInput("Stop", reportSession, "")}},
		{"an event it does not report", sockRequest{Pane: "p_1", ReportOnly: true, Input: reportInput("PreToolUse", "99999999-2222-3333-4444-555555555555", "Bash")}},
		{"not a session id", sockRequest{Pane: "p_1", ReportOnly: true, Input: reportInput("Stop", "../x", "")}},
	} {
		tc.req.Kind = "hook"
		if out, _ := n.hookRequest(context.Background(), tc.req, nil, nil); out != nil {
			t.Errorf("%s: output %v", tc.name, out)
		}
	}
	// Then one that is reported, so the absence above is not just slowness.
	_, _ = n.hookRequest(context.Background(), sockRequest{Kind: "hook", Pane: "p_1", ReportOnly: true, Input: reportInput("Stop", "77777777-2222-3333-4444-555555555555", "")}, nil, nil)
	waitFor(t, "the one report", func() bool { return len(rec.all()) >= 1 })
	time.Sleep(100 * time.Millisecond)
	if got := rec.all(); len(got) != 1 || got[0]["session_id"] != "77777777-2222-3333-4444-555555555555" {
		t.Errorf("reports = %v", got)
	}
}

// A session the user started has only these reports to go by, so they feed the turn counters (hookturn.go) as the
// plugin's hooks do: a prompt opens a turn, a Stop closes it and carries the reply's signature for the hub.
func TestReportOnlyDrivesTheTurnCounters(t *testing.T) {
	n, _ := testNode(t)
	n.flow = hooks.NewState(hooks.NewTurns(canBypassHook))
	rec := hookHub(t, n)
	report := func(sid, event, reply string) {
		b, _ := json.Marshal(hookwire.Input{HookEventName: event, SessionID: wireids.SessionID(sid), LastAssistantMessage: reply})
		_, _ = n.hookRequest(context.Background(), sockRequest{Kind: "hook", Pane: "p_1", ReportOnly: true, Input: b}, nil, nil)
	}

	report(reportSession, "UserPromptSubmit", "")
	if tr, _ := n.flow.Turns().Get(reportSession); !tr.Open() {
		t.Fatalf("a reported prompt did not open a turn: %+v", tr)
	}
	report(reportSession, "Stop", "all done")
	if tr, _ := n.flow.Turns().Get(reportSession); tr.Open() || !tr.Stopped() {
		t.Fatalf("a reported Stop did not close it: %+v", tr)
	}
	waitFor(t, "both reports", func() bool { return len(rec.all()) == 2 })
	if got := rec.all()[1]; got["report_only"] != true || got["stop_sig"] != hooks.StopSignature("all done") {
		t.Errorf("the Stop report = %v", got)
	}

	// Persona's own session is counted by its plugin's hooks; the report-only copy must not count it a second time.
	ours := "88888888-2222-3333-4444-555555555555"
	recordtest.Put(n.state, ours, recordtest.Row{Pane: "p_2", Launcher: "claude"})
	report(ours, "UserPromptSubmit", "")
	if _, ok := n.flow.Turns().Get(ours); ok {
		t.Error("a report-only prompt of a Persona session was counted")
	}
}

// The hook process: no pane, or no node socket, and it is over at once, having dialled nothing.
func TestReportHookReturnsAtOnceWithoutAPaneOrASocket(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", home)
	if !strings.HasPrefix(nodeclient.SocketPath(), home) { // never the real node's socket
		t.Skipf("socket path %s is not under the temporary home", nodeclient.SocketPath())
	}
	done := make(chan struct{})
	go func() {
		nodeclient.ReportHook(context.Background(), reportInput("Stop", reportSession, ""), "")    // no pane
		nodeclient.ReportHook(context.Background(), reportInput("Stop", reportSession, ""), "p_1") // no socket
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ReportHook waited")
	}
}

// A Claude the user started has a SessionStart with a source (startup or resume) first. Taking its process boundary
// must not make it Persona's: its prompts and Stops are still reported and counted, and nothing goes to the hub's
// node_sessions for it.
func TestReportOnlyAfterSessionStartWithSourceKeepsReporting(t *testing.T) {
	for _, source := range []string{"startup", "resume"} {
		t.Run(source, func(t *testing.T) {
			n, _ := testNode(t)
			n.flow = hooks.NewState(hooks.NewTurns(canBypassHook))
			rec := hookHub(t, n)
			puts := recordtest.Saves(n.state, reportSession)
			report := func(event, reply string) {
				in := hookwire.Input{HookEventName: event, SessionID: reportSession, Cwd: "/work/project", TranscriptPath: "/work/t.jsonl"}
				if event == "SessionStart" {
					in.Source = source
				}
				if reply != "" {
					in.LastAssistantMessage = reply
				}
				b, _ := json.Marshal(in)
				if out, _ := n.hookRequest(context.Background(), sockRequest{Kind: "hook", Pane: "p_1", ReportOnly: true, Input: b}, nil, nil); out != nil {
					t.Fatalf("%s: output %v", event, out)
				}
			}
			report("SessionStart", "")
			report("UserPromptSubmit", "")
			if tr, _ := n.flow.Turns().Get(reportSession); !tr.Open() {
				t.Fatalf("the prompt after SessionStart(%s) did not open a turn: %+v", source, tr)
			}
			report("Stop", "all done")
			if tr, _ := n.flow.Turns().Get(reportSession); tr.Open() || !tr.Stopped() {
				t.Fatalf("the Stop did not close the turn: %+v", tr)
			}
			waitFor(t, "three reports", func() bool { return len(rec.all()) == 3 })
			for i, want := range []string{"SessionStart", "UserPromptSubmit", "Stop"} {
				if got := rec.all()[i]; got["event"] != want || got["report_only"] != true || got["session_id"] != reportSession {
					t.Errorf("report %d = %v, want %s", i, got, want)
				}
			}
			if _, ours := recordtest.Get(n.state, reportSession); ours {
				t.Fatal("the user's session got a record of Persona's")
			}
			if got := puts(); len(got) != 0 {
				t.Fatalf("written to the hub: %+v", got)
			}
			if n.ultraSwitches().Since(reportSession).IsZero() {
				t.Fatal("the process boundary was not kept in memory")
			}
		})
	}
}
