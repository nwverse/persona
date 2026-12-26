//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTaskStartNamesTabAfterSlowModel(t *testing.T) {
	s, f := newQuietService(t)
	entered, gate := make(chan struct{}), make(chan struct{})
	f.tabModelEntered, f.tabModelGate, f.tabReply = entered, gate, "Async Login\n(second line is ignored)"
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	t.Cleanup(release)
	f.startReply = func(params map[string]any, sess *proto.Session) *proto.StartInstead {
		requested, _ := params["tab_name"].(string)
		sess.SpaceKind, sess.SlotID, sess.SlotName = "herdr", "w1:t1", requested
		return nil
	}
	task := PlanTask{Title: "Inspect the failure", Prompt: "Inspect the failure", Machine: "box", Cwd: "/code/app",
		Readonly: true, Permission: "plan"}
	type startResult struct {
		mid, sid string
		err      error
	}
	done := make(chan startResult, 1)
	go func() {
		mid, sid, err := s.startTaskAgent(context.Background(), &task, false)
		done <- startResult{mid, sid, err}
	}()
	var started startResult
	select {
	case started = <-done:
	case <-time.After(2 * time.Second):
		release()
		<-done
		t.Fatal("the task start waited for the naming model")
	}
	if started.err != nil || started.mid != "box" || started.sid == "" {
		release()
		t.Fatalf("start = %q/%q, %v", started.mid, started.sid, started.err)
	}
	f.mu.Lock()
	startParams := f.starts[0]
	f.mu.Unlock()
	if got := startParams["tab_name"]; got != "inspect-the-failure" {
		t.Fatalf("local placeholder = %q, want inspect-the-failure", got)
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("the returned session was not named in the background")
	}
	release()
	waitAgentTabNaming(t, s)
	f.mu.Lock()
	renames := append([]map[string]any(nil), f.sends...)
	f.mu.Unlock()
	if len(renames) != 1 {
		t.Fatalf("renames = %v", renames)
	}
	params := renames[0]["rename"].(map[string]any)
	if params["session_id"] != started.sid || params["tab_id"] != "w1:t1" ||
		params["expected_tab_name"] != "inspect-the-failure" || params["tab_name"] != "Async Login" {
		t.Fatalf("guarded rename = %v", params)
	}
	if got := s.agentNaming().DisplayName("box", proto.Session{SessionID: started.sid}); got != "Async Login" {
		t.Fatalf("display title after the guarded rename = %q", got)
	}
}

func TestLocalTabNameTaskStart(t *testing.T) {
	s, f := newQuietService(t)
	f.tabReply = "解决 PR #13875 合并冲突"
	f.startReply = func(params map[string]any, sess *proto.Session) *proto.StartInstead {
		requested, _ := params["tab_name"].(string)
		sess.SpaceKind, sess.SlotID, sess.SlotName = "herdr", "w1:t1", requested
		return nil
	}
	const title = "再解 PR #13875 合并冲突"
	task := PlanTask{Title: title, Prompt: title, Machine: "box", Cwd: "/code/app", Readonly: true, Permission: "plan"}
	_, sid, err := s.startTaskAgent(t.Context(), &task, false)
	if err != nil || sid == "" {
		t.Fatalf("start = %q, %v", sid, err)
	}
	waitAgentTabNaming(t, s)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.starts) != 1 || f.starts[0]["tab_name"] != "persona" {
		t.Fatalf("want a task start with the persona placeholder, got %v", f.starts)
	}
	if len(f.tabAsked) != 1 || !strings.Contains(f.tabAsked[0], "<task>\n"+title+"\n</task>") || !strings.Contains(f.tabAsked[0], "<title_language>Chinese</title_language>") {
		t.Fatalf("want the original task title and language hint sent for naming, got %v", f.tabAsked)
	}
	if len(f.sends) != 1 {
		t.Fatalf("renames = %v", f.sends)
	}
	rename := f.sends[0]["rename"].(map[string]any)
	if rename["session_id"] != sid || rename["expected_tab_name"] != "persona" || rename["tab_name"] != "解决 PR #13875 合并冲突" {
		t.Fatalf("guarded rename = %v", rename)
	}
}

func TestLateTabNameDoesNotOverwriteManualRename(t *testing.T) {
	s, f := newQuietService(t)
	entered, gate := make(chan struct{}), make(chan struct{})
	f.tabModelEntered, f.tabModelGate, f.tabReply = entered, gate, "Async Login"
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	t.Cleanup(release)
	current := "inspect-the-failure"
	guarded, unguarded := 0, 0
	f.answerNode(assistantwire.DeviceSessionRenameTabIfCurrent, func(_ string, raw json.RawMessage) (any, error) {
		var params map[string]any
		_ = json.Unmarshal(raw, &params)
		guarded++
		if current != params["expected_tab_name"] {
			return nil, errors.New("the tab name changed")
		}
		current = params["tab_name"].(string)
		return map[string]any{"ok": true}, nil
	})
	f.answerNode(DeviceSessionRename, func(_ string, raw json.RawMessage) (any, error) {
		var params map[string]any
		_ = json.Unmarshal(raw, &params)
		unguarded++
		current = params["tab_name"].(string)
		return map[string]any{"ok": true}, nil
	})
	s.nameAgentTabLater(assistantwire.AgentTabNameStart{MachineID: "box", SessionID: "s1", TabID: "w1:t1",
		ExpectedTabName: "inspect-the-failure", NameFrom: "Inspect the failure"})
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("the naming model was not called")
	}
	f.mu.Lock()
	current = "owner-chosen-title"
	f.mu.Unlock()
	release()
	waitAgentTabNaming(t, s)
	f.mu.Lock()
	defer f.mu.Unlock()
	if current != "owner-chosen-title" || guarded != 1 || unguarded != 0 {
		t.Fatalf("late name overwrote the owner's title: current = %q, guarded = %d, unguarded = %d", current, guarded, unguarded)
	}
}

func TestLateTabNameWaitsForStartedTab(t *testing.T) {
	s, f := newQuietService(t)
	entered, gate := make(chan struct{}), make(chan struct{})
	f.tabModelEntered, f.tabModelGate, f.tabReply = entered, gate, "Async Login"
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	t.Cleanup(release)
	f.sessions["box"] = nil
	gets := 0
	f.answerNode(DeviceSessionGet, func(_ string, _ json.RawMessage) (any, error) {
		gets++
		if gets == 1 {
			return map[string]any{"ok": false}, nil
		}
		return map[string]any{"ok": true, "session": proto.Session{SessionID: "s1", SpaceKind: "herdr", SlotID: "w1:t1", SlotName: "inspect-the-failure"}}, nil
	})
	s.nameAgentTabLater(assistantwire.AgentTabNameStart{MachineID: "box", SessionID: "s1",
		ExpectedTabName: "inspect-the-failure", NameFrom: "Inspect the failure"})
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("the naming model was not called")
	}
	release()
	waitAgentTabNaming(t, s)
	f.mu.Lock()
	defer f.mu.Unlock()
	if gets < 2 || len(f.sends) != 1 {
		t.Fatalf("session reads = %d, renames = %v", gets, f.sends)
	}
	params := f.sends[0]["rename"].(map[string]any)
	if params["tab_id"] != "w1:t1" || params["expected_tab_name"] != "inspect-the-failure" || params["tab_name"] != "Async Login" {
		t.Fatalf("guarded rename after the tab appeared = %v", params)
	}
}

// An Orca start is named the same way (#17043): the placeholder Orca shows is the expected name, the tab found once
// the node lists it, and the rename goes through the node's guarded call.
func TestOrcaStartTabNamedLater(t *testing.T) {
	s, f := newQuietService(t)
	entered, gate := make(chan struct{}), make(chan struct{})
	f.tabModelEntered, f.tabModelGate, f.tabReply = entered, gate, "Async Login"
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	t.Cleanup(release)
	listed := proto.Session{SessionID: "s1", SpaceKind: "orca", SlotID: "tab1", TabID: "tab1", SlotName: "inspect-the-failure"}
	start := agentTabNameStart("box", proto.Session{SessionID: "s1", SpaceKind: "orca"}, "inspect-the-failure", "Inspect the failure")
	if start.ExpectedTabName != "inspect-the-failure" || start.TabID != "" {
		t.Fatalf("start = %+v", start)
	}
	if got := agentTabNameStart("box", listed, "requested", "x"); got.ExpectedTabName != "inspect-the-failure" || got.TabID != "tab1" {
		t.Fatalf("an Orca tab's own label is the expected name: %+v", got)
	}
	f.sessions["box"] = nil
	gets := 0
	f.answerNode(DeviceSessionGet, func(_ string, _ json.RawMessage) (any, error) {
		gets++
		if gets == 1 {
			return map[string]any{"ok": false}, nil
		}
		return map[string]any{"ok": true, "session": listed}, nil
	})
	s.nameAgentTabLater(start)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		release()
		t.Fatal("the naming model was not called")
	}
	release()
	waitAgentTabNaming(t, s)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sends) != 1 {
		t.Fatalf("renames = %v", f.sends)
	}
	params := f.sends[0]["rename"].(map[string]any)
	if params["tab_id"] != "tab1" || params["expected_tab_name"] != "inspect-the-failure" || params["tab_name"] != "Async Login" {
		t.Fatalf("guarded rename of the Orca tab = %v", params)
	}
}

func TestAgentTabNamingLanguagesAndPrefix(t *testing.T) {
	for _, tc := range []struct{ prompt, reply, wantLang, want string }{
		{"[体验测试] 复测：只读列出 ~/persona-test-hub 的文件…", "只读列出测试目录的文件", "Chinese", "[体验测试] 只读列出测试目录的文件"},
		{"[体验测试] 复测：只读列出 ~/persona-test-hub 的文件…", "list-test-hub-files", "Chinese", ""},
		{"[Test] List files in ~/persona-test-hub", "List test hub files", "English", "[Test] List test hub files"},
		{"[体験テスト] ~/persona-test-hub のファイルを一覧表示", "テストディレクトリのファイル一覧", "Japanese", "[体験テスト] テストディレクトリのファイル一覧"},
	} {
		s, f := newQuietService(t)
		f.tabReply = tc.reply
		s.nameAgentTabLater(assistantwire.AgentTabNameStart{MachineID: "box", SessionID: "s1", TabID: "w1:t1", ExpectedTabName: "persona", NameFrom: tc.prompt})
		waitAgentTabNaming(t, s)
		if len(f.tabAsked) != 1 || !strings.Contains(f.tabAsked[0], "<title_language>"+tc.wantLang+"</title_language>") {
			t.Fatalf("prompt=%q asked=%v wantLang=%q", tc.prompt, f.tabAsked, tc.wantLang)
		}
		if got := s.agentNaming().DisplayName("box", proto.Session{SessionID: "s1"}); got != tc.want {
			t.Fatalf("prompt=%q reply=%q display=%q want=%q", tc.prompt, tc.reply, got, tc.want)
		}
		if tc.want != "" && (len(f.sends) != 1 || f.sends[0]["rename"].(map[string]any)["tab_id"] != "w1:t1" || f.sends[0]["rename"].(map[string]any)["tab_name"] != tc.want) {
			t.Fatalf("prompt=%q rename=%v", tc.prompt, f.sends)
		}
	}
}

// A runtime session (such as T3 Code) receives the explicit task title on session.start, skips detached tab naming,
// and never records a local placeholder in InitialTitle that would mask the runtime's own title.
func TestRuntimeSessionReceivesExplicitTitleAndSkipsTabNaming(t *testing.T) {
	s, f := newQuietService(t)
	f.tabReply = "Should Not Be Called"
	f.startReply = func(params map[string]any, sess *proto.Session) *proto.StartInstead {
		sess.SourceKind = proto.SourceRuntime
		sess.Title, _ = params["title"].(string)
		return nil
	}
	const wantTitle = "修复 T3 Code 任务标题同步"
	task := PlanTask{Title: wantTitle, Prompt: "Fix the mismatch between Persona and T3 Code titles", Machine: "box", Cwd: "/code/app",
		Readonly: true, Permission: "plan"}
	_, sid, err := s.startTaskAgent(t.Context(), &task, false)
	if err != nil || sid == "" {
		t.Fatalf("start = %q, %v", sid, err)
	}
	waitAgentTabNaming(t, s)
	f.mu.Lock()
	if len(f.starts) != 1 || f.starts[0]["title"] != wantTitle || f.starts[0]["tab_name"] != "persona" {
		t.Fatalf("starts = %v, want explicit title %q and tab_name persona", f.starts, wantTitle)
	}
	if _, hasPlaceholder := f.starts[0]["title_placeholder"]; hasPlaceholder {
		t.Fatalf("planned task start unexpectedly marked title_placeholder: %v", f.starts[0])
	}
	if len(f.tabAsked) != 0 || len(f.sends) != 0 {
		t.Fatalf("runtime session triggered tab naming: asked=%v sends=%v", f.tabAsked, f.sends)
	}
	f.mu.Unlock()

	// agentTabNameStart returns empty for SourceRuntime, and nameStartedAgent does not write InitialTitle.
	rtSess := proto.Session{SessionID: "t3code-thr-9", SourceKind: proto.SourceRuntime, Title: "T3 Generated Title"}
	if got := agentTabNameStart("box", rtSess, "fix-the-build", "Fix the build"); got != (assistantwire.AgentTabNameStart{}) {
		t.Fatalf("agentTabNameStart(SourceRuntime) = %+v, want empty", got)
	}
	s.nameStartedAgent(t.Context(), "box", rtSess, "fix-the-build")
	row := rtSess
	s.agentNaming().NameRow("box", &row)
	if row.Title != "T3 Generated Title" {
		t.Fatalf("runtime session title masked by InitialTitle: got %q, want %q", row.Title, "T3 Generated Title")
	}

	// agent_start without an existing to-do marks title_placeholder; with an existing to-do sends its explicit title.
	res, err := s.runTool(t.Context(), "box", "main", "agent_start", json.RawMessage(`{"machine":"box","cwd":"/code/app","prompt":"Inspect the login timeout"}`))
	if err != nil || strings.Contains(res, "no agent was started") {
		t.Fatalf("unlinked agent_start: %q, %v", res, err)
	}
	todo, err := s.newTodo(t.Context(), "登录超时排查", "Inspect login timeout", "main", "", false)
	if err != nil {
		t.Fatal(err)
	}
	res, err = s.runTool(t.Context(), "box", "main", "agent_start", json.RawMessage(`{"machine":"box","cwd":"/code/app","todo_id":"`+todo.ID+`","prompt":"Inspect the login timeout"}`))
	if err != nil || strings.Contains(res, "no agent was started") {
		t.Fatalf("linked agent_start: %q, %v", res, err)
	}
	f.mu.Lock()
	if len(f.starts) != 3 {
		f.mu.Unlock()
		t.Fatalf("starts = %v, want 3 starts", f.starts)
	}
	if f.starts[1]["title_placeholder"] != true {
		f.mu.Unlock()
		t.Fatalf("unlinked agent_start = %v, want title_placeholder=true", f.starts[1])
	}
	if f.starts[2]["title"] != "登录超时排查" || f.starts[2]["title_placeholder"] != nil {
		f.mu.Unlock()
		t.Fatalf("linked agent_start = %v, want explicit todo title without title_placeholder", f.starts[2])
	}
	f.mu.Unlock()

	// startTaskSuccessor and startRoleWorker also forward explicit titles without marking title_placeholder.
	last := proto.Session{MachineID: "box", SessionID: "t3code-old", Cwd: "/code/app", Launcher: "claude", Agent: "claude", SourceKind: proto.SourceRuntime}
	if _, err := s.startTaskSuccessor(t.Context(), todo, last, "Continue investigating timeout"); err != nil {
		t.Fatalf("startTaskSuccessor: %v", err)
	}
	resolved := assistantwire.ResolvedLaunchWire{Machine: "box", Todo: todo.ID, Runtime: "claude", LegacyLauncher: "claude", Workdir: "/code/app"}
	if _, err := s.startRoleWorker(t.Context(), todo, resolved, nil, nil, "Review the login fix", "代码审查 · 登录超时", ""); err != nil {
		t.Fatalf("startRoleWorker: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.starts) != 5 {
		t.Fatalf("starts = %v, want 5 starts", f.starts)
	}
	if f.starts[3]["title"] != "登录超时排查" || f.starts[3]["title_placeholder"] != nil {
		t.Fatalf("startTaskSuccessor = %v, want explicit todo title", f.starts[3])
	}
	if f.starts[4]["title"] != "代码审查 · 登录超时" || f.starts[4]["title_placeholder"] != nil {
		t.Fatalf("startRoleWorker = %v, want explicit stage title", f.starts[4])
	}
}
