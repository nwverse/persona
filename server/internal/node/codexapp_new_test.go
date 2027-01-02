//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestCodexAppCLIPrefersBundleThenPATH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows bundle and npm detection have native fixtures")
	}
	bin := t.TempDir()
	pathCLI := filepath.Join(bin, "codex")
	if err := os.WriteFile(pathCLI, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	withBundledCodex(t, "")
	if got, err := codexAppCLI(); err != nil || got != pathCLI {
		t.Fatalf("PATH CLI: %q, %v", got, err)
	}
	bundle := fakeBundledCodex(t)
	withBundledCodex(t, bundle)
	if got, err := codexAppCLI(); err != nil || got != bundle {
		t.Fatalf("bundle override: %q, %v", got, err)
	}
}

// New Agent with the Codex App's launcher starts the chat with the App's codex (no turn), then the App opens it and
// runs its first message: the chat is the App's, in its sidebar, and Persona lists it as one of the App's chats.
func TestNewAgentWithTheCodexAppLauncherStartsTheChatInTheApp(t *testing.T) {
	n, bus, seed, opened := codexAppNode(t)
	res, err := n.handle(context.Background(), "launchers.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(res); !strings.Contains(string(b), `"name":"codex-app","base_url":"","model":"","source":"codex_app","agent":"codex"`) {
		t.Fatalf("launchers: %s", b)
	}
	dir := t.TempDir()
	s, err := startCodexApp(t, n, map[string]any{"cwd": dir, "launcher": "codex-app", "prompt": "Fix the CSV export\nand test it"})
	if err != nil {
		t.Fatal(err)
	}
	seeds := seed.seeded()
	if len(seeds) != 1 || seeds[0].dir != dir || seeds[0].title != "Fix the CSV export" || seeds[0].home != n.codexHome() {
		t.Fatalf("seeded %+v", seeds)
	}
	thread := seeds[0].thread
	if s.SessionID != thread || s.Cwd != dir || s.Agent != "codex" || s.Title != "Fix the CSV export" {
		t.Fatalf("session %+v", s)
	}
	if len(*opened) != 1 || (*opened)[0] != thread {
		t.Fatalf("opened %v", *opened)
	}
	var p map[string]any
	select {
	case p = <-bus.turns:
	case <-time.After(10 * time.Second):
		t.Fatal("the App ran no turn")
	}
	req := p["turnStart"].(map[string]any)["request"].(map[string]any)
	if in := req["input"].([]any)[0].(map[string]any); req["threadId"] != thread || in["text"] != "Fix the CSV export\nand test it" {
		t.Fatalf("turn %v", req)
	}
	if !(*codexRound)(nil).Chat(codexdaemon.NewSource(n.codexHome(), thread, codexhistory.RolloutPath(n.codexHome(), thread))) {
		t.Fatal("not listed as one of the App's chats")
	}
}

func TestCodexAppSettingsChangeSupersedesPendingSetup(t *testing.T) {
	for _, tc := range []struct {
		name, model, effort, wantModel, wantEffort string
		refused                                    bool
	}{
		{name: "model only", model: "gpt-y", wantModel: "gpt-y", wantEffort: "high"},
		{name: "effort only", effort: "low", wantModel: "gpt-x", wantEffort: "low"},
		{name: "both", model: "gpt-y", effort: "low", wantModel: "gpt-y", wantEffort: "low"},
		{name: "new model reconciles effort", model: "gpt-low", wantModel: "gpt-low", wantEffort: "low"},
		{name: "new model has no effort", model: "gpt-plain", wantModel: "gpt-plain"},
		{name: "incompatible explicit effort", model: "gpt-plain", effort: "high", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, bus, _, _ := codexAppNode(t)
			resetCodexPool(n)
			n.codexPool.Configure(proto.CodexConfig{LegacyHome: n.codexHome()})
			withCodexAppModels(t, n, n.codexHome(), map[string]agentexec.CodexModelEfforts{
				"gpt-x": {Levels: []string{"low", "high"}}, "gpt-y": {Levels: []string{"low", "high"}},
				"gpt-low": {Levels: []string{"low"}, Def: "low"}, "gpt-plain": {},
			})
			thread := newUUID()
			path := writeCodexAppRollout(t, n.codexHome(), thread, codexdesktop.ClientName, t.TempDir())
			bus.later = thread
			id := n.codexPool.PublicID(n.codexHome(), thread)
			recordtest.Put(n.state, id, recordtest.Row{Launcher: codexdesktop.Launcher, Cwd: filepath.Dir(path),
				DesktopPendingModel: "gpt-x", DesktopPendingEffort: "high"})
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			err := n.codexPool.DesktopModes(ctx, id, codexdaemon.NewSource(n.codexHome(), thread, path), tc.model, "", tc.effort)
			state, _ := recordtest.Get(n.state, id)
			if tc.refused {
				if err == nil || state.DesktopPendingModel != "gpt-x" || state.DesktopPendingEffort != "high" || n.settings.CodexLedger(&n.mu).Desktop(id) != (modelpool.DesktopPick{}) {
					t.Fatalf("incompatible patch changed pending or confirmed settings: %+v, %v", state, err)
				}
				if len(bus.settings) != 0 {
					t.Fatal("incompatible patch reached the desktop")
				}
				return
			}
			if err != nil || state.DesktopPendingModel != "" || state.DesktopPendingEffort != "" {
				t.Fatalf("successful patch left older setup pending: %+v, %v", state, err)
			}
			select {
			case request := <-bus.settings:
				settings, _ := request["threadSettings"].(map[string]any)
				actualEffort, _ := settings["effort"].(string)
				if settings["model"] != tc.wantModel || actualEffort != tc.wantEffort {
					t.Fatalf("partial patch did not resolve the remaining setup: %v", request)
				}
			default:
				t.Fatal("settings were not confirmed by the desktop")
			}
			if err := n.sender().Send(ctx, id, "hello", nil, inputwire.SendOptions{}); err != nil {
				t.Fatal(err)
			}
			if len(bus.settings) != 0 {
				t.Fatal("first message replayed superseded settings")
			}
			if pick := n.settings.CodexLedger(&n.mu).Desktop(id); pick.Model() != tc.wantModel || pick.Effort() != tc.wantEffort {
				t.Fatalf("first message changed the confirmed choice: %+v", pick)
			}
		})
	}
}

func TestCodexAppSettingsFailureRetriesOnCreatedSession(t *testing.T) {
	n, bus, seed, _ := codexAppNode(t)
	resetCodexPool(n)
	n.codexPool.Configure(proto.CodexConfig{LegacyHome: n.codexHome()})
	withCodexAppModels(t, n, n.codexHome(), map[string]agentexec.CodexModelEfforts{
		"gpt-x": {Levels: []string{"low", "high"}, Def: "low"},
	})
	var persisted []byte
	recordtest.OnSave(n.state, func(_ string, state recordtest.Row) {
		var err error
		persisted, err = json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
	})
	bus.mu.Lock()
	bus.refuse = "thread-stream-owner-unavailable"
	bus.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s, err := n.newCodexAppChat(ctx, runtimeStartParams{
		Cwd: t.TempDir(), Launcher: codexdesktop.Launcher, Prompt: "hello", Model: "gpt-x", Effort: "high",
	}, "")
	if s == nil {
		t.Fatalf("settings failure lost the created session: %v", err)
	}
	checkDesktopCreationError(t, err, s.SessionID)
	var re *rpc.Error
	if !errors.As(err, &re) || !strings.Contains(string(re.Data), `"first_message_delivered":"none"`) {
		t.Fatalf("settings failure claimed a possible first message: %v", err)
	}
	if s.Model != "" || s.Effort != "" || n.settings.CodexLedger(&n.mu).Desktop(s.SessionID) != (modelpool.DesktopPick{}) {
		t.Fatalf("unconfirmed settings were reported as applied: %+v", s)
	}
	// The shared creation response and a node restart must keep setup intent on this native ID.
	_, _ = n.creationResultWithTodo(s, err, "", "creation", "incarnation", "")
	var saved recordtest.Row
	if err := json.Unmarshal(persisted, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.DesktopPendingModel != "gpt-x" || saved.DesktopPendingEffort != "high" {
		t.Fatalf("initial setup was not persisted: %+v", saved)
	}
	n.state = newRecords()
	n.codexPool.Connect(n.peer, n.state, n.execution())
	recordtest.Load(n.state, map[string]recordtest.Row{s.SessionID: saved})
	if err := n.sender().Send(ctx, s.SessionID, "hello", nil, inputwire.SendOptions{}); refusalCode(err) != "codex_refused" {
		t.Fatalf("retry ignored the failed initial setup: %v", err)
	}
	select {
	case turn := <-bus.turns:
		t.Fatalf("message reached the desktop before settings were confirmed: %v", turn)
	default:
	}
	if state, _ := recordtest.Get(n.state, s.SessionID); state.DesktopPendingModel != "gpt-x" || state.DesktopPendingEffort != "high" {
		t.Fatalf("failed retry erased setup intent: %+v", state)
	}
	bus.mu.Lock()
	bus.refuse = ""
	bus.mu.Unlock()
	if err := n.sender().Send(ctx, s.SessionID, "hello", nil, inputwire.SendOptions{}); err != nil {
		t.Fatalf("retry could not finish setup on the original native session: %v", err)
	}
	seeds := seed.seeded()
	if len(seeds) != 1 || n.codexPool.PublicID(n.codexHome(), seeds[0].thread) != s.SessionID {
		t.Fatalf("retry duplicated the native session: %+v", seeds)
	}
	for range 3 {
		select {
		case settings := <-bus.settings:
			values, _ := settings["threadSettings"].(map[string]any)
			if settings["conversationId"] != seeds[0].thread || values["model"] != "gpt-x" || values["effort"] != "high" {
				t.Fatalf("retry changed setup intent or the native session: %v", settings)
			}
		default:
			t.Fatal("retry did not reapply the requested settings before sending")
		}
	}
	select {
	case turn := <-bus.turns:
		if turn["conversationId"] != seeds[0].thread {
			t.Fatalf("retry sent to another native session: %v", turn)
		}
	case <-ctx.Done():
		t.Fatal("retry sent no first message")
	}
	if state, _ := recordtest.Get(n.state, s.SessionID); state.DesktopPendingModel != "" || state.DesktopPendingEffort != "" {
		t.Fatalf("confirmed setup was left pending: %+v", state)
	}
	if pick := n.settings.CodexLedger(&n.mu).Desktop(s.SessionID); pick.Model() != "gpt-x" || pick.Effort() != "high" {
		t.Fatalf("confirmed settings were not exposed: %+v", pick)
	}
}

// A confirmation for the pair read before a newer pending selection was recorded must not erase that selection. The
// driver reads the pair first and applies settings outside the record lock, so a late answer can meet a newer row.
func TestCodexAppConfirmationKeepsANewerPendingSelection(t *testing.T) {
	n, _, _, _ := codexAppNode(t)
	id := newUUID()
	recordtest.Put(n.state, id, recordtest.Row{Launcher: codexdesktop.Launcher, Cwd: t.TempDir(),
		DesktopPendingModel: "gpt-y", DesktopPendingEffort: "low"})

	// Late confirmation of the previous pair (gpt-x/high).
	n.state.ConfirmDesktopPending(id, "gpt-x", "high")
	got, _ := recordtest.Get(n.state, id)
	if got.DesktopPendingModel != "gpt-y" || got.DesktopPendingEffort != "low" || got.DesktopSeedRetry != nil {
		t.Fatalf("stale confirmation erased the newer selection: %+v", got)
	}

	// The confirmation matching the current pair clears it.
	n.state.ConfirmDesktopPending(id, "gpt-y", "low")
	got, _ = recordtest.Get(n.state, id)
	if got.DesktopPendingModel != "" || got.DesktopPendingEffort != "" {
		t.Fatalf("matching confirmation left the pending pair: %+v", got)
	}
}

// With no folder the chat gets one of its own where the App keeps a chat in no project, named after the title.
func TestACodexAppStartWithNoFolderGetsOneWhereTheAppKeepsChats(t *testing.T) {
	n, _, seed, _ := codexAppNode(t)
	day := filepath.Join(n.home, "Documents", "Codex", time.Now().Format("2006-01-02"))
	if err := os.MkdirAll(filepath.Join(day, "csv-export"), 0o755); err != nil { // another chat's
		t.Fatal(err)
	}
	s, err := startCodexApp(t, n, map[string]any{"cwd": "", "launcher": "codex-app", "prompt": "CSV export: 修复编码\nand the rest"})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(day, "csv-export-2"); s.Cwd != want || seed.seeded()[0].dir != want {
		t.Fatalf("cwd %s, want %s", s.Cwd, want)
	}
	if st, err := os.Stat(s.Cwd); err != nil || !st.IsDir() {
		t.Fatal("its folder was not made")
	}
}

// What the App could not run as asked is refused before a chat is started: no first message (a chat with none is not
// in the App's sidebar), a read-only plan, a folder that is not there, a secret hand-off, the App not running.
func TestACodexAppStartRefusesWhatTheAppCannotRun(t *testing.T) {
	n, _, seed, opened := codexAppNode(t)
	dir := t.TempDir()
	for _, c := range []struct {
		params map[string]any
		code   string
		says   string
	}{
		{map[string]any{"cwd": dir, "launcher": "codex-app", "prompt": "  "}, "", "第一条消息"},
		{map[string]any{"cwd": dir, "launcher": "codex-app", "task_instructions": "Keep the task scope."}, "codex_needs_prompt", ""},
		{map[string]any{"cwd": dir, "launcher": "codex-app", "prompt": "look", "permission_mode": "plan"}, "readonly_unsupported", ""},
		{map[string]any{"cwd": filepath.Join(dir, "a", "b"), "launcher": "codex-app", "prompt": "hi"}, "", "does not exist"},
		{map[string]any{"cwd": dir, "launcher": "codex-app", "prompt": "hi", "secret_ticket": strings.Repeat("a", 64)}, "secret_env_agent", ""},
	} {
		_, err := startCodexApp(t, n, c.params)
		var re *rpc.Error
		if err == nil || c.code != "" && (!errors.As(err, &re) || re.Code != c.code) || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%v: %v, want %q %q", c.params, err, c.code, c.says)
		}
	}
	if len(seed.seeded()) != 0 || len(*opened) != 0 {
		t.Fatalf("seeded %v, opened %v", seed.seeded(), *opened)
	}
	n.home = t.TempDir() // a home with no bus: the App is not running for it
	noFakeCodexBus(t)
	_, err := startCodexApp(t, n, map[string]any{"cwd": dir, "launcher": "codex-app", "prompt": "hi"})
	if code, data := refusalOf(t, err); code != "codex_read_only" || data["delivered"] != sessionexec.DeliveredNone {
		t.Fatalf("no App: %v", err)
	}
}

// The launcher is offered where the App runs for the node's Codex home and a Codex CLI is found; a login shell's of
// its name runs instead. Its models are the App's; Settings › Models' Test has nothing to run; no terminal runs it.
func TestTheCodexAppLauncherIsOfferedWhereTheAppRuns(t *testing.T) {
	n, _, _, _ := codexAppNode(t)
	list, added := codexdesktop.OfferLauncher([]proto.Launcher{{Name: "codex"}}, n.sessionScope != nil, n.codexHome(), codexAppCLI)
	if !added || list[1] != (proto.Launcher{Name: "codex-app", Source: "codex_app", Agent: "codex", DisplayName: "Codex App"}) {
		t.Fatalf("list %+v", list)
	}
	if models, err := n.launcherModels(context.Background(), "codex-app", "", false); err != nil || models.Agent != "codex" || len(models.Models) != 0 || models.Locked != "" {
		t.Fatalf("models %+v %v", models, err)
	}
	cacheJSON := `{"models":[
		{"slug":"acme/gpt-5-pro","display_name":"Acme gpt-5-pro","visibility":"list","default_reasoning_level":"medium","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"},{"effort":"high"}]},
		{"slug":"beta/gpt-5-pro","display_name":"Beta gpt-5-pro","visibility":"list","default_reasoning_level":"high","supported_reasoning_levels":[{"effort":"high"},{"effort":"xhigh"}]},
		{"slug":"hidden/internal","visibility":"hide"}
	]}`
	if err := os.WriteFile(filepath.Join(n.codexHome(), "models_cache.json"), []byte(cacheJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(n.codexHome(), "config.toml"), []byte("model = \"beta/gpt-5-pro\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if models, err := n.launcherModels(context.Background(), "codex-app", "", true); err != nil || models.Locked != "" || len(models.Models) != 2 || models.Models[0].ID != "acme/gpt-5-pro" || models.Models[0].Name != "Acme gpt-5-pro" || !models.Models[1].Default {
		t.Fatalf("cached models %+v %v", models, err)
	}
	if !n.knownLauncher(context.Background(), "codex-app") {
		t.Fatal("not known")
	}
	if c := n.launcherCheckWith(context.Background(), "codex-app", launcherCheckOpts{}); c.Error != codexAppCheckMsg {
		t.Fatalf("check %+v", c)
	}
	if _, err := n.runAgentInPane(context.Background(), "w1:p1", "codex-app"); !errors.Is(err, errCodexAppLauncherInTerminal) {
		t.Errorf("Run Agent Here: %v", err)
	}
	if got, err := terminalLauncher("codex-app", sidA); err != nil || got != "codex" {
		t.Errorf("resume: %q %v", got, err)
	}
	if _, err := terminalLauncher("codex-app", ""); !errors.Is(err, errCodexAppLauncherInTerminal) {
		t.Errorf("terminal start: %v", err)
	}
	old := codexAppCLI
	codexAppCLI = func() (string, error) { return "", errors.New("no codex") }
	if _, added := codexdesktop.OfferLauncher(nil, n.sessionScope != nil, n.codexHome(), codexAppCLI); added {
		t.Error("offered with no Codex CLI")
	}
	codexAppCLI = old
	n.home = t.TempDir() // the original home still has the fake App listener
	noFakeCodexBus(t)
	if _, added := codexdesktop.OfferLauncher(nil, n.sessionScope != nil, n.codexHome(), codexAppCLI); added {
		t.Error("offered with the App not running")
	}
	shellLaunchers(t, "codex-app")
	if isCodexAppLauncher("codex-app") {
		t.Error("the login shell's codex-app is not the App's")
	}
}

// A chat Persona started in the App is one of the App's chats without a record in the App's state, and its subagents
// are the App's subagents; Persona's other Codex threads (the assistant's, originator "persona") are not.
func TestPersonasAppChatsAreTheAppsChats(t *testing.T) {
	home, _ := startFakeCodexBus(t, "x")
	chat := writeCodexAppRollout(t, home, "aaaaaaaa-0000-4000-8000-000000000001", codexdesktop.ClientName, "/w")
	assistant := writeCodexAppRollout(t, home, "aaaaaaaa-0000-4000-8000-000000000002", "persona", "/w")
	sub := filepath.Join(home, "sub.jsonl")
	os.WriteFile(sub, []byte(`{"type":"session_meta","payload":{"originator":"`+codexdesktop.ClientName+`","source":{"subagent":{"thread_spawn":{"parent_thread_id":"aaaaaaaa-0000-4000-8000-000000000001","depth":1}}}}}`+"\n"), 0o600)
	if !(*codexRound)(nil).Chat(codexdaemon.NewSource(home, "aaaaaaaa-0000-4000-8000-000000000001", chat)) {
		t.Error("Persona's App chat is not the App's")
	}
	if (*codexRound)(nil).Chat(codexdaemon.NewSource(home, "aaaaaaaa-0000-4000-8000-000000000002", assistant)) {
		t.Error("the assistant's thread taken for the App's")
	}
	if o := readCodexOriginIn(sub, nil); !o.Desktop() || o.Parent() == "" || (*codexRound)(nil).Chat(codexdaemon.NewSource(home, "sub", sub)) {
		t.Errorf("subagent origin %+v", o)
	}
}
