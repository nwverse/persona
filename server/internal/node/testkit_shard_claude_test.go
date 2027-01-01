package node

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/acceptloop"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/ccplugin"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// Universal claude helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

// W10-1e1: shared cluster fixtures/helpers referenced across shard boundaries or by untagged
// tests. Moved here (not copied) from the cluster test files; every shard compiles this file.

// writeClaudePID writes ~/.claude/sessions/<pid>.json naming the session a claude process runs.
func writeClaudePID(t *testing.T, home string, pid int, id string) {
	t.Helper()
	dir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"pid": pid, "sessionId": id})
	if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(pid)+".json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// startCmd is the command a Claude start types into its herdr pane (and herdr's resume of it evals): the node's
// directory in front and the assistant's environment left out (agentenv.go), herdr told the agent is Claude
// (HERDR_AGENT), then the launcher with Persona's flags.
func startCmd(launcher, args, dir string) string { return claudeCmd(launcher, args, dir, shellQuote) }

// writeClaudeProc writes sessions/<pid>.json as a running claude does, with the given fields.
func writeClaudeProc(t *testing.T, home string, pid int, fields map[string]any) {
	t.Helper()
	dir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	fields["pid"] = pid
	b, _ := json.Marshal(fields)
	if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(pid)+".json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func claudeRoot(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "projects"), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func shortPluginWaits(n *Node) {
	n.pluginDelivery = ccplugin.NewDelivery(500*time.Millisecond, 300*time.Millisecond, 600*time.Millisecond, 0)
}

// pluginPost is one request of the plugin's: the status and the JSON answer.
func pluginPost(t *testing.T, c *http.Client, what string, body map[string]any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	res, err := c.Post("http://persona/claude-plugin/v1/"+what, "application/json", strings.NewReader(string(b)))
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, out
}

// pluginSocket serves n's node socket at a short path of its own (the node's own path is the user's), and gives a
// client for it: what the Persona plugin's $.http.fetch is, from this test's process (the claude whose sessions/<pid>.json
// writeOutsideClaude writes).
func pluginSocket(t *testing.T, n *Node) *http.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "ccp")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "n.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var mu sync.Mutex
	conns := map[net.Conn]struct{}{}
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		acceptloop.Run(ctx, ln, t.Logf, func(c net.Conn) {
			mu.Lock()
			conns[c] = struct{}{}
			mu.Unlock()
			wg.Add(1)
			go func() {
				defer func() {
					mu.Lock()
					delete(conns, c)
					mu.Unlock()
					wg.Done()
				}()
				n.serveSock(ctx, c)
			}()
		})
	}()
	t.Cleanup(func() {
		cancel()
		_ = ln.Close()
		<-acceptDone // no handler can add a connection or outlive the test's cleanup now
		mu.Lock()
		for c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
		wg.Wait()
		_ = os.RemoveAll(dir)
	})
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		}}}
}

// shortPeerWait shortens how long a send waits for the session to take a message.
func shortPeerWait(t *testing.T, d time.Duration) {
	old := peerConfirmWait
	peerConfirmWait = d
	t.Cleanup(func() { peerConfirmWait = old })
}

// noPaneEnv makes every claude read as running outside the engines' panes (no pane variable in its environment).
func noPaneEnv(t *testing.T) {
	old := paneEnvOfPID
	paneEnvOfPID = func(int) map[string]string { return nil }
	t.Cleanup(func() { paneEnvOfPID = old })
}

// outsideClaude writes the sessions/<pid>.json of a claude outside Persona's panes (this test's own pid: alive),
// with its inbox, and the key file next to it.
func writeOutsideClaude(t *testing.T, home, id, entrypoint, status string, inbox *fakeInbox, extra map[string]any) {
	t.Helper()
	fields := map[string]any{"sessionId": id, "cwd": home, "kind": "interactive", "entrypoint": entrypoint, "status": status,
		"version": "2.1.308"}
	if inbox != nil {
		fields["messagingSocketPath"], fields["peerProtocol"] = inbox.path, 1
		fields["peerFeatures"] = []string{"notify_idle", "artifact_yield"}
	}
	for k, v := range extra {
		fields[k] = v
	}
	writeClaudeProc(t, home, os.Getpid(), fields)
	if inbox != nil {
		writeInboxKey(t, home, os.Getpid(), inbox.path, inbox.token)
	}
}

// writeClaudeRun writes a Claude transcript in dir whose lines carry these entrypoints, one exchange each.
func writeClaudeRun(t *testing.T, dir, id string, age time.Duration, entrypoints ...string) string {
	t.Helper()
	var b strings.Builder
	for i, ep := range entrypoints {
		fmt.Fprintf(&b, `{"type":"user","uuid":"u%d","timestamp":"2026-11-05T07:31:12Z","cwd":"/src/app","entrypoint":%q,"message":{"role":"user","content":[{"type":"text","text":"summarize the diff"}]}}`+"\n", i, ep)
		fmt.Fprintf(&b, `{"type":"assistant","uuid":"a%d","timestamp":"2026-11-05T07:31:20Z","entrypoint":%q,"message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`+"\n", i, ep)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(p, []byte(b.String()+strings.Repeat(" ", 4096)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	_ = os.Chtimes(p, at, at)
	return p
}

// useSignedInClaudeProbe isolates restart tests from the developer machine's Claude login and CLI version.
func useSignedInClaudeProbe(t *testing.T) {
	t.Helper()
	fakeClaudeHomeBash(t, `case " $* " in
  *" auth status "*) echo '{"loggedIn":true,"authMethod":"api_key_helper","apiProvider":"firstParty"}'; exit 0 ;;
  *" --version"*) echo '2.1.308' ;;
esac
`)
}

// claudeHome lays out a home with the default ~/.claude and a profile directory, each with a transcript.
func claudeHome(t *testing.T) (*Node, string) {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	profile := filepath.Join(home, ".config", "cc", "work")
	for dir, id := range map[string]string{filepath.Join(home, ".claude"): "aaaaaaaa-0000-0000-0000-000000000001", profile: "bbbbbbbb-0000-0000-0000-000000000002"} {
		p := filepath.Join(dir, "projects", "-src-app")
		_ = os.MkdirAll(p, 0o700)
		_ = os.WriteFile(filepath.Join(p, id+".jsonl"), []byte("{}\n"), 0o600)
		_ = os.MkdirAll(filepath.Join(dir, "sessions"), 0o700)
	}
	n := &Node{home: home}

	testConfigDirs(n, map[int]string{4242: profile})
	return n, profile
}

func workingClaude() map[string]any {
	return claudeAgent(sidA, proto.StatusWorking, "w1:p1", "w1:t1", "w1", "/tmp/s", "")
}

func claudeCmd(launcher, args, dir string, q func(string) string) string {
	return inAgentEnv(dir, "HERDR_AGENT=claude "+launcher+" "+args+" --settings "+q(filepath.Join(dir, "claude-settings.json"))+
		" --mcp-config "+q(filepath.Join(dir, "mcp.json"))+" --allowedTools "+q(ownToolsRule), q)
}

func (p *fakePlugin) messages() []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]map[string]any(nil), p.got...)
}

func (p *fakePlugin) take(m map[string]any) {
	p.mu.Lock()
	p.got = append(p.got, m)
	mode := p.mode
	p.mu.Unlock()
	text, _ := m["text"].(string)
	switch mode {
	case "submit":
		line, _ := json.Marshal(map[string]any{"type": "user", "uuid": newUUID(), "sessionId": p.session,
			"timestamp": time.Now().UTC().Format(time.RFC3339Nano), "message": map[string]any{"role": "user", "content": text},
			"origin": map[string]any{"kind": "plugin", "name": "persona", "asUser": true}, "promptSource": "system"})
		f, err := os.OpenFile(p.transcript, os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = f.Write(append(line, '\n'))
			_ = f.Close()
		}
		pluginPost(p.t, p.c, "ack", map[string]any{"session_id": p.session, "id": m["id"], "submitted": true})
	case "queue":
		line, _ := json.Marshal(map[string]any{"type": "queue-operation", "operation": "enqueue", "sessionId": p.session,
			"timestamp": time.Now().UTC().Format(time.RFC3339Nano), "content": text})
		f, err := os.OpenFile(p.transcript, os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = f.Write(append(line, '\n'))
			_ = f.Close()
		}
		pluginPost(p.t, p.c, "ack", map[string]any{"session_id": p.session, "id": m["id"], "submitted": true})
	case "refuse":
		pluginPost(p.t, p.c, "ack", map[string]any{"session_id": p.session, "id": m["id"], "submitted": false, "reason": "late"})
	}
}

func startFakePlugin(t *testing.T, c *http.Client, session, transcript, mode string) *fakePlugin {
	return startFakePluginAs(t, c, session, transcript, mode, "0.1.0", nil)
}

// fakePlugin is Persona's plugin in a session: it polls, and does with each message what its mode says. "submit"
// writes the prompt into the transcript as Claude Code does for a plugin's asUser prompt, then says submitted;
// "queue" writes the queue entry Claude Code writes for one submitted while a turn runs or a dialog waits, then says
// submitted; "refuse" says it did not submit; "silent" takes the message and does nothing.
type fakePlugin struct {
	t          *testing.T
	c          *http.Client
	session    string
	transcript string

	mu    sync.Mutex
	mode  string
	got   []map[string]any
	ready chan struct{} // the first authenticated HTTP poll completed
}

// startFakePluginAs is startFakePlugin for a plugin of version with capabilities (0.2.0: busy_input, interrupt).
func startFakePluginAs(t *testing.T, c *http.Client, session, transcript, mode, version string, caps []string) *fakePlugin {
	p := &fakePlugin{t: t, c: c, session: session, transcript: transcript, mode: mode, ready: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		var ready sync.Once
		for ctx.Err() == nil {
			b, _ := json.Marshal(map[string]any{"session_id": session, "plugin_version": version, "engine_version": "2.1.308", "capabilities": caps, "wait_ms": 1000})
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://persona/claude-plugin/v1/poll", strings.NewReader(string(b)))
			res, err := c.Do(req)
			if err != nil {
				select {
				case <-ctx.Done():
				case <-time.After(20 * time.Millisecond):
				}
				continue
			}
			var answer struct {
				Messages []map[string]any `json:"messages"`
			}
			decodeErr := json.NewDecoder(res.Body).Decode(&answer)
			res.Body.Close()
			if res.StatusCode == http.StatusOK && decodeErr == nil {
				ready.Do(func() { close(p.ready) })
			}
			for _, m := range answer.Messages {
				p.take(m)
			}
		}
	}()
	return p
}

// fakeClaudeIn is a headless claude's stdin: it keeps the user messages written to it and answers the queue's
// control requests as Claude Code 2.1.322 does (assistant_queue.go).
type fakeClaudeIn struct {
	p *nodeassistant.Process

	mu       sync.Mutex
	users    []fakeUserLine
	controls []map[string]any
	taken    map[string]bool // ids claude took in already: cancel_async_message answers cancelled false
	sendNow  string          // the interrupt's send_now answer
	refuse   string          // an error for every control request (a Claude Code without them)
	// queueAtOnce: claude says it queued a user message before the write returns, as its reader may get the line
	// before the writer goes on (assistant_round_hold_test.go).
	queueAtOnce bool
	failUsers   error                        // the write of every user message fails with it
	onControl   func(request map[string]any) // runs before a control request is answered, no lock held
}

type fakeUserLine struct {
	id   string
	text string // the last text block: the user's words
}

func (f *fakeClaudeIn) Write(b []byte) (int, error) {
	var m struct {
		Type      string         `json:"type"`
		UUID      string         `json:"uuid"`
		RequestID string         `json:"request_id"`
		Request   map[string]any `json:"request"`
		Message   struct {
			Content []map[string]any `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return 0, err
	}
	var answer *agentexec.ControlResponse
	f.mu.Lock()
	switch m.Type {
	case "user":
		if err := f.failUsers; err != nil {
			f.mu.Unlock()
			return 0, err
		}
		text, _ := m.Message.Content[len(m.Message.Content)-1]["text"].(string)
		f.users = append(f.users, fakeUserLine{id: m.UUID, text: text})
		if f.queueAtOnce {
			defer f.p.CommandLifecycle(m.UUID, "queued")
		}
	case "control_request":
		f.controls = append(f.controls, m.Request)
		a := agentexec.ControlResponse{RequestID: agentexec.ControlRequestID(m.RequestID), Subtype: "success"}
		switch {
		case f.refuse != "":
			a.Subtype, a.Error = "error", agentexec.ControlError(f.refuse)
		case m.Request["subtype"] == "cancel_async_message":
			id, _ := m.Request["message_uuid"].(string)
			a.Response, _ = json.Marshal(map[string]bool{"cancelled": !f.taken[id]})
		case m.Request["subtype"] == "interrupt":
			a.Response, _ = json.Marshal(map[string]any{"send_now": f.sendNow})
		}
		answer = &a
	}
	onControl := f.onControl
	f.mu.Unlock()
	if answer != nil {
		if onControl != nil {
			onControl(m.Request)
		}
		f.p.ControlResponse(*answer)
	}
	return len(b), nil
}

func (f *fakeClaudeIn) Close() error { return nil }

func (f *fakeClaudeIn) userLines() []fakeUserLine {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.users)
}

func (f *fakeClaudeIn) requests() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.controls)
}

func writeFakeClaudeTranscript(t *testing.T, n *Node, id string) {
	t.Helper()
	dir := filepath.Join(n.home, ".claude", "projects", "-assistant")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(`{"type":"user"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fakeClaudeHome puts a fake claude on PATH, run through the interactive zsh the assistant starts in.
func fakeClaudeHome(t *testing.T, script string) {
	t.Helper()
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("no zsh")
	}
	fakeClaudeHomeFiles(t, script)
}

// fakeClaudeSignedIn, put before a fake claude's script, answers the sign-in check (`claude auth status --json`,
// claudeauth.go) as a signed-in Claude Code. A cold start in a new private profile and the launcher check ask it
// first; a script that does not answer it keeps the check waiting out claudeAuthTimeout (20 s), after which the start
// or the check goes on just as it does for a signed-in profile.
const fakeClaudeSignedIn = `case " $* " in *" auth status "*) echo '{"loggedIn":true}'; exit 0 ;; esac
`

// fakeClaudeHomeBash uses the assistant's production bash fallback for a regression that must execute without zsh.
func fakeClaudeHomeBash(t *testing.T, script string) {
	t.Helper()
	// bash is the login shell where zsh is missing; a Windows node runs PowerShell, and a bare bash there is WSL's.
	if _, err := exec.LookPath("bash"); err != nil && runtime.GOOS != "windows" {
		t.Fatalf("no bash: %v", err)
	}
	fakeClaudeHomeFiles(t, script)
	// Only here: the launcher profile probe dates every shell file it reads (assistant_profile_probe.go), and the
	// zsh fixtures settle only ~/.zshrc, so a fresh ~/.bashrc beside it would read as a profile still being edited.
	bashrc := filepath.Join(os.Getenv("HOME"), ".bashrc")
	_ = os.WriteFile(bashrc, nil, 0o600)
	settleFile(t, bashrc)
}

// replaceFakeClaude makes script the fake home's claude (claude.exe on Windows, #32726), dated back as one nobody is
// installing: a kept launcher probe is reused only then, and each check starts a login shell otherwise (#42516).
func replaceFakeClaude(t *testing.T, script string) {
	t.Helper()
	settleFile(t, fakeexe.WriteMode(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\n"+fakeexe.ClaudeToolsReady(script), 0o700))
}

func fakeClaudeHomeFiles(t *testing.T, script string) {
	t.Helper()
	// Short: tests put the node's data directory at $HOME/.persona, and the runner's socket mirror lives under
	// $HOME/.cache when a data directory is too long for its sockets.
	home := shortTempDir(t)
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	replaceFakeClaude(t, script)
	// The launcher's zsh is a login shell on macOS (shellFlagFor), and /etc/zprofile's path_helper puts /etc/paths and
	// /etc/paths.d ahead of the PATH below: Homebrew's /opt/homebrew/bin among them, so a claude installed there would
	// answer instead of the fake. The shell keeps the PATH it started with, as on Linux, where it is no login shell:
	// ~/.zshenv, read before /etc/zprofile, keeps it, and ~/.zprofile, read after, puts it back. All are dated back
	// (settleFile), as a profile nobody is editing.
	for name, text := range map[string]string{
		".zshrc":    "",
		".zshenv":   "persona_test_path=$PATH\n",
		".zprofile": "[[ -n $persona_test_path ]] && PATH=$persona_test_path\n",
	} {
		writeFile(t, filepath.Join(home, name), text)
		settleFile(t, filepath.Join(home, name))
	}
	// The fake claude is meant to work, so mark its first-run setup finished: the launcher check's onboarding gate
	// (claude_start_signin.go) otherwise stops before it ever runs.
	writeFile(t, filepath.Join(home, ".claude.json"), `{"hasCompletedOnboarding":true}`)
	t.Setenv("ZDOTDIR", home)
	path := bin + string(os.PathListSeparator) + "/usr/bin" + string(os.PathListSeparator) + "/bin"
	if runtime.GOOS == "windows" {
		path = bin // PowerShell starts claude.exe from here; Windows has no /usr/bin
	}
	installTestToolPath(t, path)
	// Clear shell-inherited gateway/model vars so assertions measure only the launcher's declaration (#10365).
	for _, k := range append([]string{"CLAUDE_CODE_AUTO_COMPACT_WINDOW", "CLAUDE_CODE_MAX_CONTEXT_TOKENS", "ENABLE_TOOL_SEARCH", "ANTHROPIC_BASE_URL"}, nodeassistant.ClaudeModelVars()...) {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	// Nor the machine's managed Claude Code policy (claudeEndpoint and resumeModelOf read it first).
	managed, managedPaths, managedDirs := claudeManagedSettingsFiles, secgate.ClaudeManagedSettings, secgate.ClaudeManagedSettingsDirs
	claudeManagedSettingsFiles = func() []string { return nil }
	secgate.ClaudeManagedSettings, secgate.ClaudeManagedSettingsDirs = nil, nil
	t.Cleanup(func() {
		claudeManagedSettingsFiles, secgate.ClaudeManagedSettings, secgate.ClaudeManagedSettingsDirs = managed, managedPaths, managedDirs
	})
}

func hookCommands(t *testing.T, s map[string]any, event string) []string {
	t.Helper()
	hooks, _ := s["hooks"].(map[string]any)
	list, _ := hooks[event].([]any)
	var out []string
	for _, m := range list {
		for _, h := range m.(map[string]any)["hooks"].([]any) {
			out = append(out, h.(map[string]any)["command"].(string))
		}
	}
	return out
}

// claudeComesUp lists the claude a start types into pane w1:p1 as the session it starts (--session-id or --resume),
// its empty input box on the screen, when up says yes to the typed command.
func claudeComesUp(t *testing.T, f *fakeHerdr, cwd string, up func(typed string) bool) {
	t.Helper()
	plain, ansi := screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi")
	comesUpWhen(f, "w1:p1", up)
	f.after(func(c herdrCall) {
		if c.Method != "pane.send_input" || str(c.Params["pane_id"]) != "w1:p1" {
			return
		}
		typed := str(c.Params["text"])
		if !up(typed) {
			return
		}
		id := ""
		if m := sessionIDArg.FindStringSubmatch(typed); m != nil {
			id = m[1]
		} else if i := strings.Index(typed, "--resume "); i >= 0 {
			id = strings.Fields(typed[i+len("--resume "):])[0]
		}
		if id != "" {
			f.setScreens("w1:p1", plain, ansi)
			f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(id, proto.StatusIdle, "w1:p1", "w1:t1", "w1", cwd, "")}, nil))
		}
	})
}

func claudeIn(pane, id, status string) host.Agent {
	return host.Agent{Agent: "claude", AgentSession: &host.AgentSession{Kind: "id", Value: id}, AgentStatus: status,
		PaneID: pane, Cwd: "/work/repo"}
}

type emptyStartInput struct {
	Type    string `json:"type"`
	Message struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"message"`
}

func emptyStartUserInputs(t *testing.T, stdin string) []emptyStartInput {
	t.Helper()
	var inputs []emptyStartInput
	for line := range strings.SplitSeq(strings.TrimSpace(stdin), "\n") {
		if line == "" {
			continue
		}
		var input emptyStartInput
		if err := json.Unmarshal([]byte(line), &input); err != nil {
			t.Fatal(err)
		}
		if input.Type == "user" {
			inputs = append(inputs, input)
		}
	}
	return inputs
}

const fakeCLIAuthStatus = testkit.ClaudeCLIAuthStatus

// fakeCLI is the machine's claude -p in cliTest: it appends its args to $CLI_FAKE_DIR/cli-argv and keeps its
// CLAUDE_CONFIG_DIR in cli-profile, can refuse startup from refuse-session-id or refuse-resume, keeps every stdin line
// in stdin.jsonl, answers control requests (an error from
// control-mode-error.json, control-model-error.json or control-effort-error.json, held while control-hold exists,
// after the lines in control-extra.jsonl, exiting at control-exit), and plays a fixed turn for each user message (no
// result while $CLI_FAKE_DIR/hold exists, no turn at all while silent does).
const fakeCLI = testkit.ClaudeCLIStart + `echo '{"type":"system","subtype":"init"}'
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$CLI_FAKE_DIR/stdin.jsonl"
  case "$line" in
    *'"type":"control_request"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      if [ -f "$CLI_FAKE_DIR/control-extra.jsonl" ]; then cat "$CLI_FAKE_DIR/control-extra.jsonl"; fi
      if [ -f "$CLI_FAKE_DIR/control-hold" ]; then
        printf '%s\n' "$id" > "$CLI_FAKE_DIR/control-waiting"
        while [ -f "$CLI_FAKE_DIR/control-hold" ]; do sleep 0.02; done
      fi
      if [ -f "$CLI_FAKE_DIR/control-exit" ]; then exit 0; fi
      case "$line" in
        *'"subtype":"set_permission_mode"'*|*'"subtype":"apply_flag_settings"'*|*'"subtype":"set_model"'*)
          case "$line" in
            *'"subtype":"set_permission_mode"'*) error_file="$CLI_FAKE_DIR/control-mode-error.json" ;;
            *'"subtype":"set_model"'*) error_file="$CLI_FAKE_DIR/control-model-error.json" ;;
            *) error_file="$CLI_FAKE_DIR/control-effort-error.json" ;;
          esac
          if [ -f "$error_file" ]; then
            printf '{"type":"control_response","response":{"subtype":"error","request_id":"%s","error":%s}}\n' "$id" "$(cat "$error_file")"
          else
            echo "{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":\"$id\"}}"
          fi ;;
        *) echo "{\"type\":\"control_response\",\"response\":{\"subtype\":\"error\",\"request_id\":\"$id\",\"error\":\"unsupported\"}}" ;;
      esac ;;
    *'"type":"user"'*)
      if [ -e "$CLI_FAKE_DIR/silent" ]; then continue; fi
      echo '{"type":"stream_event","event":{"type":"message_start","message":{"usage":{"input_tokens":5}}},"parent_tool_use_id":null}'
      echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hel"}},"parent_tool_use_id":null}'
      echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"lo"}},"parent_tool_use_id":null}'
      echo '{"type":"stream_event","event":{"type":"message_stop"},"parent_tool_use_id":null}'
      if [ ! -e "$CLI_FAKE_DIR/hold" ]; then echo '{"type":"result","subtype":"success","result":"hello"}'; fi ;;
  esac
done
`

type cliFixture struct {
	n   *Node
	fh  *fakeHub
	dir string // $CLI_FAKE_DIR
	log *syncBuffer
}

// cliTest is a node whose assistant conversations run fakeCLI as the machine's claude, with a fake hub.
func cliTest(t *testing.T) *cliFixture {
	return cliTestHome(t, fakeClaudeHome)
}

// cliTestBash runs a regression through the production bash fallback instead of skipping on a host without zsh.
func cliTestBash(t *testing.T) *cliFixture {
	return cliTestHome(t, fakeClaudeHomeBash)
}

func cliTestHome(t *testing.T, home func(*testing.T, string)) *cliFixture {
	t.Helper()
	home(t, fakeCLI)
	dir := t.TempDir()
	t.Setenv("CLI_FAKE_DIR", dir)
	n := codexTestNode(t)
	// Every conversation runs in a runner under the node data dir; use a short private directory so the runner's
	// unix socket paths fit (the default t.TempDir() name is long, #23124).
	nodeDir, err := os.MkdirTemp("", "pr4-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(nodeDir) })
	n.dir = nodeDir
	writeNodeClaudeSettings(t, n.dir, n.bin)
	buf := &syncBuffer{}
	n.logger = log.New(buf, "", 0)
	fh := withFakeHub(t, n)
	// Every process it started, the warm spare and any retired attempt too, has exited when the test ends:
	// The live set (nodeassistant.EachLive) is the test binary's, and a later test reading it (update_inventory.go) would find one still running.
	t.Cleanup(func() { n.seat().ReapConnection(n.execution(), restartRecords{}, keeperStopGrace, keeperKillWait) })
	return &cliFixture{n: n, fh: fh, dir: dir, log: buf}
}

// fakeLaunch makes the node's personad a `personad launch <name>` that runs the machine's claude (fakeCLI) with the
// args after the launcher's name: a managed launcher's conversation then starts as a shell launcher's does.
func (f *cliFixture) fakeLaunch(t *testing.T) {
	t.Helper()
	f.n.bin = fakeexe.WriteMode(t, filepath.Join(os.Getenv("HOME"), "bin", "personad"), "#!/bin/sh\nshift 2\nexec claude \"$@\"\n", 0o700)
}

// cliExec is a start's model configuration as the hub resolves it (a fingerprint came).
func cliExec() modelExecution {
	return modelExecution{Fingerprint: "fp"}
}

// cliWait waits for what a conversation's process does, with room for a loaded machine.
func cliWait(t *testing.T, what string, ok func() bool) {
	t.Helper()
	waitWithin(t, 10*time.Second, what, ok)
}

func (f *cliFixture) file(name string) string {
	b, _ := os.ReadFile(filepath.Join(f.dir, name))
	return string(b)
}

// holdsInput is the test helper of that name on p's fake CLI, which read the message and starts no turn with it.
func (f *cliFixture) holdsInput(t *testing.T, p *nodeassistant.Process, queued bool) {
	t.Helper()
	writeFile(t, filepath.Join(f.dir, "silent"), "")
	id := holdsInput(t, p, queued, agentexec.ProcessInput{})
	cliWait(t, "the CLI to read the message", func() bool { return strings.Contains(f.file("stdin.jsonl"), id) })
}

func (f *cliFixture) proc(id string) *nodeassistant.Process { return f.n.localSessionProc(id) }

// idle waits for the end of the turn as the node publishes it (assistantSessionsIn): an idle process and no model
// recovery still holding the turn. busy alone is not enough: a recovery that moves to the next model registers the
// replacement process before it marks it busy and sends it the retry, and that gap is still the same turn (#3815).
func (f *cliFixture) idle(t *testing.T, id string) {
	t.Helper()
	cliWait(t, "the turn's result", func() bool { return f.turnOver(id) })
}

// turnOver: conversation id has a registered process that is not busy, and no recovery holds its turn.
func (f *cliFixture) turnOver(id string) bool {
	f.n.mu.Lock()
	p, recovering := f.n.processes.Session(id), f.n.processes.Recoveries().Of(id) != nil
	f.n.mu.Unlock()
	if p == nil || recovering {
		return false
	}
	return !p.Turning()
}

func (f *cliFixture) session(t *testing.T, id string) proto.Session {
	t.Helper()
	for _, s := range f.n.assistantSessionsIn(nil) {
		if s.SessionID == id {
			return s
		}
	}
	t.Fatalf("no session %s", id)
	return proto.Session{}
}

func newInstructionNode(t *testing.T) *Node {
	t.Helper()
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	n, _ := testNode(t)
	n.dir, n.bin, n.logger = t.TempDir(), "/opt/example/personad", log.New(io.Discard, "", 0)
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return n
}

func interjectLog(t *testing.T) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(os.Getenv("HOME"), "stdin.jsonl"))
	return string(b)
}

func (f *cliFixture) starts() int {
	n := 0
	for _, line := range strings.Split(f.file("cli-argv"), "\n") {
		if strings.Contains(line, "--model") {
			n++
		}
	}
	return n
}

func mcpFlag(t *testing.T, flags []string, key string) string {
	t.Helper()
	i := slices.Index(flags, key)
	if i < 0 || i+1 >= len(flags) {
		t.Fatalf("missing %s in %v", key, flags)
	}
	return flags[i+1]
}

func prepareAssistantForTest(t *testing.T, n *Node, dir string, connectors []string, clis map[string]string) string {
	t.Helper()
	params, err := json.Marshal(map[string]any{"dir": dir, "claude_md": "# Example", "connectors": connectors, "clis": clis})
	if err != nil {
		t.Fatal(err)
	}
	out, err := n.handle(context.Background(), "assistant.prepare", params)
	if err != nil {
		t.Fatal(err)
	}
	return out.(map[string]any)["cwd"].(string)
}

// settleFile dates path back past profileProbeSettle, as a ~/.zshrc nobody is editing.
func settleFile(t *testing.T, path string) { settleFileBy(t, path, time.Hour) }

// settleFileBy dates path back by ago: two edits settled by different amounts keep different times on a file system
// that keeps only whole seconds.
func settleFileBy(t *testing.T, path string, ago time.Duration) {
	t.Helper()
	old := time.Now().Add(-ago)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}
