package node

import (
	"context"
	desktopws "github.com/nwverse/persona/server/internal/node/taskworkspace/desktop"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit/codexdriver"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexDesktopFollowsTheAppsSidebar(t *testing.T) {
	home := t.TempDir()
	state := `{
		"electron-thread-read-state-v1": {"version": 1, "unreadByIdentity": {"acct": {"local:h": ["t-unread"]}}},
		"projectless-thread-ids": ["t-chat"],
		"thread-project-assignments": {"t-assigned": {"projectKind": "local", "projectId": "p1"}},
		"local-projects": {"p1": {"name": "Alpha", "rootPaths": ["/work/alpha"]}, "p2": {"name": "Beta", "rootPaths": ["/work/beta"]}}
	}`
	os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte(state), 0o600)
	done := filepath.Join(home, "done.jsonl")
	os.WriteFile(done, []byte(`{"type":"event_msg","payload":{"type":"task_started"}}`+"\n"+`{"type":"event_msg","payload":{"type":"task_complete"}}`+"\n"), 0o600)
	n := &Node{home: home}
	now := time.Now()
	list := []proto.Session{
		{SessionID: "t-assigned", Cwd: "/elsewhere", UpdatedAt: now},
		{SessionID: "t-chat", Cwd: "/work/beta/x", UpdatedAt: now},
		{SessionID: "t-old", Cwd: "/work/beta/y", UpdatedAt: now.Add(-100 * time.Hour), Status: proto.StatusOffline},
		{SessionID: "t-unread", Cwd: "/work/beta", UpdatedAt: now},
	}
	for i := range list {
		src := codexdaemon.NewSource(home, list[i].SessionID, done)
		codexdesktop.LoadSidebar(home, codexDesktopProjectSnapshot).Place(&list[i], src.Desktop(), list[i].SessionID, false, func() bool { return n.codexSourceArchived(list[i].SessionID, src, nil) })
	}
	codexdesktop.SlotSessions(list)
	names := []string{list[0].SpaceName, list[1].SpaceName, list[2].SpaceName, list[3].SpaceName}
	if names[0] != "Alpha" || names[1] != "Codex 对话" || names[2] != "Beta" || names[3] != "Beta" {
		t.Fatalf("spaces = %v", names)
	}
	if list[3].Status != proto.StatusDone || list[0].Status != proto.StatusIdle || list[2].Status != proto.StatusOffline {
		t.Fatalf("status: unread %s, read %s, old %s", list[3].Status, list[0].Status, list[2].Status)
	}
	if list[3].SlotIndex != 0 || list[2].SlotIndex != 1 {
		t.Fatalf("slots: %d %d", list[3].SlotIndex, list[2].SlotIndex)
	}
}

func TestCodexOriginTellsAppChatsFromCLIAndSubagents(t *testing.T) {
	home, _ := startFakeCodexBus(t, "x")
	write := func(name, meta string) codexdaemon.Source {
		p := filepath.Join(home, name+".jsonl")
		os.WriteFile(p, []byte(`{"type":"session_meta","payload":`+meta+"}\n"), 0o600)
		return codexdaemon.NewSource(home, name, p)
	}
	os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte(`{"projectless-thread-ids":["app","work"]}`), 0o600)
	app := write("app", `{"originator":"Codex Desktop","source":"vscode"}`)
	work := write("work", `{"originator":"codex_work_desktop","source":"vscode"}`)
	tool := write("tool", `{"originator":"Codex Desktop","source":"vscode"}`)
	workTool := write("work-tool", `{"originator":"codex_work_desktop","source":"vscode"}`)
	cli := write("cli", `{"originator":"codex-tui","source":"cli"}`)
	sub := write("sub", `{"originator":"Codex Desktop","source":{"subagent":{"thread_spawn":{"parent_thread_id":"app","depth":1}}}}`)
	workSub := write("work-sub", `{"originator":"codex_work_desktop","source":{"subagent":{"thread_spawn":{"parent_thread_id":"work","depth":1}}}}`)
	if !(*codexRound)(nil).Chat(app) || !(*codexRound)(nil).Chat(work) || (*codexRound)(nil).Chat(cli) || (*codexRound)(nil).Chat(sub) || (*codexRound)(nil).Chat(workSub) || (*codexRound)(nil).Chat(tool) || (*codexRound)(nil).Chat(workTool) {
		t.Fatal("only a chat the App lists goes through its bus")
	}
	if o := readCodexOriginIn(cli.Path(), nil); !o.CLI() || o.Desktop() {
		t.Fatalf("cli origin = %+v", o)
	}
	if o := readCodexOriginIn(sub.Path(), nil); o.Parent() != "app" || !o.Desktop() {
		t.Fatalf("subagent origin = %+v", o)
	}
	if o := readCodexOriginIn(workSub.Path(), nil); o.Parent() != "work" || !o.Desktop() {
		t.Fatalf("work subagent origin = %+v", o)
	}
}

func TestCodexSharedOriginNeedsSidebarMembership(t *testing.T) {
	home := t.TempDir()
	state := `{
		"projectless-thread-ids": ["listed", "cli", "subagent", "parented"],
		"thread-project-assignments": {"assigned": {"projectKind": "local", "projectId": "p1"}},
		"local-projects": {"p1": {"name": "Alpha"}}
	}`
	if err := os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	pass := newListRound()
	for _, tt := range []struct {
		name, metadata string
		spaceID        string
	}{
		{"listed", `"source":"vscode"`, "codex-chats:" + home},
		{"assigned", `"source":"vscode"`, desktopws.ProjectID(home, "p1")},
		{"unlisted", `"source":"vscode"`, ""},
		{"cli", `"source":"cli"`, ""},
		{"subagent", `"source":"vscode","thread_source":"subagent"`, ""},
		{"parented", `"source":"vscode","parent_thread_id":"listed"`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := filepath.Join(home, tt.name+".jsonl")
			line := `{"type":"session_meta","payload":{"originator":"persona",` + tt.metadata + "}}\n"
			if err := os.WriteFile(p, []byte(line), 0o600); err != nil {
				t.Fatal(err)
			}
			src := codexdaemon.NewSource(home, tt.name, p)
			wantDesktop := tt.spaceID != ""
			if got := pass.codexFacts().Chat(src); got != wantDesktop {
				t.Fatalf("desktop chat = %t, want %t", got, wantDesktop)
			}
			n := &Node{}
			s := proto.Session{SessionID: tt.name, Capabilities: &proto.SessionCapabilities{}}
			n.decorateCodexSessionIn(&s, src, home, map[string]string{}, pass.codexFacts())
			if s.SpaceID != tt.spaceID {
				t.Fatalf("space ID = %q, want %q", s.SpaceID, tt.spaceID)
			}
		})
	}
}

// A Codex thread's row says when the thread began: its rollout's first line, read once with its origin and shared by
// every row of it (#5120). A first line with no time says nothing.
func TestCodexRowStartedAt(t *testing.T) {
	n, home := testNode(t)
	write := func(name, line string) codexdaemon.Source {
		p := filepath.Join(home, name+".jsonl")
		os.WriteFile(p, []byte(line+"\n"), 0o600)
		return codexdaemon.NewSource(home, name, p)
	}
	timed := write("timed", `{"timestamp":"2026-11-12T08:30:00.123Z","type":"session_meta","payload":{"originator":"codex-tui","source":"cli"}}`)
	untimed := write("untimed", `{"type":"session_meta","payload":{"originator":"codex-tui","source":"cli"}}`)
	row := func(src codexdaemon.Source) proto.Session {
		s := proto.Session{SessionID: src.Thread(), Capabilities: &proto.SessionCapabilities{}}
		n.decorateCodexSessionIn(&s, src, "", map[string]string{}, nil)
		return s
	}
	a, b := row(timed), row(timed)
	if want := time.Date(2026, 11, 12, 8, 30, 0, 123e6, time.UTC); !a.StartedAt().Equal(want) || a.Hierarchy != b.Hierarchy {
		t.Fatalf("started %v (shared %v), want %v", a.StartedAt(), a.Hierarchy == b.Hierarchy, want)
	}
	if s := row(untimed); s.Hierarchy != nil {
		t.Fatalf("no time, no hierarchy: %+v", s.Hierarchy)
	}
}

func TestFileFollowsAMovedTranscript(t *testing.T) {
	n, home := testNode(t)
	id := "0e000000-0000-4000-8000-000000000001"
	a, b := filepath.Join(home, "a.jsonl"), filepath.Join(home, "b.jsonl")
	os.WriteFile(a, []byte(`{"type":"session_meta","payload":{}}`+"\n"), 0o600)
	n.localTranscripts.Paths().SetNow(id, a)
	f, err := n.files().Open(id)
	if err != nil {
		t.Fatal(err)
	}
	os.Rename(a, b)
	n.localTranscripts.Paths().SetNow(id, b)
	if g, _ := n.files().Open(id); g != f || g.Where() != b {
		t.Fatalf("still reading %s", f.Where())
	}
}

// Only a chat of the App whose turn runs can be interrupted from the phone; its subagents stop with it.
func TestCodexDesktopChatInterruptsWhileItsTurnRuns(t *testing.T) {
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte(`{"projectless-thread-ids":["t-run","t-sub","t-done"]}`), 0o600)
	running := filepath.Join(home, "running.jsonl")
	os.WriteFile(running, []byte(`{"type":"event_msg","payload":{"type":"task_started"}}`+"\n"), 0o600)
	done := filepath.Join(home, "done.jsonl")
	os.WriteFile(done, []byte(`{"type":"event_msg","payload":{"type":"task_started"}}`+"\n"+`{"type":"event_msg","payload":{"type":"task_complete"}}`+"\n"), 0o600)
	n := &Node{home: home}
	place := func(thread, path string, subagent bool) proto.Session {
		s := proto.Session{SessionID: thread, UpdatedAt: time.Now(), Capabilities: &proto.SessionCapabilities{Send: !subagent}}
		src := codexdaemon.NewSource(home, thread, path)
		codexdesktop.LoadSidebar(home, codexDesktopProjectSnapshot).Place(&s, src.Desktop(), thread, subagent, func() bool { return n.codexSourceArchived(s.SessionID, src, nil) })
		return s
	}
	if s := place("t-run", running, false); s.Status != proto.StatusWorking || !s.Capabilities.Interrupt {
		t.Fatalf("running chat: %s, interrupt %v", s.Status, s.Capabilities.Interrupt)
	}
	if s := place("t-sub", running, true); s.Capabilities.Interrupt {
		t.Fatal("a running subagent is interruptible on its own")
	}
	if s := place("t-done", done, false); s.Capabilities.Interrupt {
		t.Fatalf("a finished chat (%s) is interruptible", s.Status)
	}
}

// session.interrupt for a chat of the App goes to the App, as a message does.
func TestInterruptCodexSendsAnAppChatsStopToTheApp(t *testing.T) {
	home, bus := startFakeCodexBus(t, appChat)
	if err := os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte(`{"projectless-thread-ids":["`+appChat+`"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "rollout.jsonl")
	meta := `{"type":"session_meta","payload":{"id":"` + appChat + `","originator":"Codex Desktop","source":"vscode"}}` + "\n"
	if err := os.WriteFile(path, []byte(meta+`{"type":"event_msg","payload":{"type":"task_started"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n := remoteTestNode(t)
	id := n.codexPool.Register(home, appChat, path)
	if err := n.codexPool.InterruptSession(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	select {
	case p := <-bus.stops:
		if p["conversationId"] != appChat {
			t.Fatalf("stopped %v", p["conversationId"])
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no interrupt reached the App")
	}
}

func TestSessionFocusReturnsUnboundStatusAndRefusesMutations(t *testing.T) {
	n := &Node{}
	res, err := request(t, n, "session.focus", map[string]any{"session_id": "s1", "action": "status"})
	if err != nil {
		t.Fatalf("status request failed: %v", err)
	}
	if res["session"] != "s1" || res["revision"] != "unbound" || res["enabled"] != false || res["bound"] != false {
		t.Fatalf("unexpected unbound status response: %v", res)
	}
	rows, ok := res["rows"].([]any)
	if !ok || len(rows) != 0 {
		t.Fatalf("expected empty rows array, got %T %v", res["rows"], res["rows"])
	}
	if _, err := request(t, n, "session.focus", map[string]any{"session_id": "s1", "action": "hold", "id": "m1", "text": "hi", "revision": "0"}); err == nil {
		t.Fatal("mutation control unexpectedly succeeded")
	}
	if _, err := request(t, n, "session.focus", map[string]any{"action": "status"}); err == nil {
		t.Fatal("status without session_id unexpectedly succeeded")
	}
}

// useCodexQueueCLI makes cli what finds the CLI of the App's own queue for a home, for the test.
func useCodexQueueCLI(t *testing.T, cli func(home string) string) {
	t.Helper()
	old := codexdesktop.CodexDesktopQueueCLI
	codexdesktop.CodexDesktopQueueCLI = cli
	t.Cleanup(func() { codexdesktop.CodexDesktopQueueCLI = old })
}

// fakeCodexBus plays the Codex App's IPC bus: it answers initialize, asks the new client a discovery question (as the
// App does for other clients' requests), and has one window owning `owned`.
type fakeCodexBus struct {
	owned  string
	opened atomic.Bool // the App was asked to open `later`: from then on it owns it too
	later  string
	turns  chan map[string]any
	stops  chan map[string]any // interrupt requests the owning window took
	asked  chan bool           // the client answered the bus's discovery question

	// The owning window's thread settings (codex_desktop_effort.go): the updates it took, the effort it reads back,
	// and how it answers an update (an error, not applied, applied but read back unchanged).
	settings   chan map[string]any
	mu         sync.Mutex
	model      string
	effort     *string
	refuse     string
	notApplied bool
	unchanged  bool
}

// holds: the window owns the request's thread.
func (b *fakeCodexBus) holds(params map[string]any) bool {
	return params["conversationId"] == b.owned || b.opened.Load() && params["conversationId"] == b.later
}

func startFakeCodexBus(t *testing.T, owned string) (home string, bus *fakeCodexBus) {
	t.Helper()
	home, l := listenFakeCodexBus(t)
	bus = &fakeCodexBus{owned: owned, turns: make(chan map[string]any, 1), stops: make(chan map[string]any, 1), asked: make(chan bool, 1), settings: make(chan map[string]any, 4)}
	codexdriver.ServeBus(t, home, l, codexdriver.Bus{Owned: owned, Holds: bus.holds, Turns: bus.turns, Stops: bus.stops, Asked: bus.asked, Settings: bus.settings, Models: bus})
	return home, bus
}

func (b *fakeCodexBus) Update(params map[string]any) (string, bool) {
	b.mu.Lock()
	refuse, applied := b.refuse, !b.notApplied
	ts, _ := params["threadSettings"].(map[string]any)
	if refuse == "" && applied && !b.unchanged {
		if mod, _ := ts["model"].(string); mod != "" {
			b.model = mod
		}
		if e, _ := ts["effort"].(string); e != "" {
			b.effort = &e
		}
	}
	b.mu.Unlock()
	return refuse, applied
}

func (b *fakeCodexBus) Read() (string, *string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.model, b.effort
}
