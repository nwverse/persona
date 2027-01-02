package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentprompt"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings/featurechoice/choicetest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

type notesStore struct {
	*roleBoundaryStore
	stubTodoWrites
	rt          *platformtest.RestartTodos
	memEntries  []proto.AssistantEntry
	supMu       sync.Mutex
	supervision map[string]db.TodoSupervisionRow
}

func newNotesStore(mem *platformtest.MemStore, entries []proto.AssistantEntry) *notesStore {
	var mu sync.Mutex
	return &notesStore{
		roleBoundaryStore: newRoleBoundaryStore(mem),
		rt:                platformtest.NewRestartTodos(&mu, map[string]db.TodoRow{}),
		memEntries:        entries,
		supervision:       map[string]db.TodoSupervisionRow{},
	}
}

func (s *notesStore) NewestAssistantEntries(context.Context, proto.AssistantEntriesParams, bool) (proto.AssistantEntriesResult, error) {
	return proto.AssistantEntriesResult{Entries: append([]proto.AssistantEntry(nil), s.memEntries...)}, nil
}
func (s *notesStore) ListTodos(ctx context.Context) ([]db.TodoRow, error) { return s.rt.ListTodos(ctx) }
func (s *notesStore) ListAllTodoSpaces(ctx context.Context) ([]db.TodoSpaceRow, error) {
	return s.rt.ListAllTodoSpaces(ctx)
}
func (s *notesStore) ListAllTodoAgents(ctx context.Context) ([]db.TodoAgentRow, error) {
	return s.rt.ListAllTodoAgents(ctx)
}
func (s *notesStore) ListTodoThreads(ctx context.Context) (map[string]db.TodoThread, error) {
	return s.rt.ListTodoThreads(ctx)
}
func (s *notesStore) ListTodoSources(ctx context.Context) (map[string]db.TodoSource, error) {
	return s.rt.ListTodoSources(ctx)
}
func (s *notesStore) CreateTodo(ctx context.Context, r db.TodoRow) error {
	return s.rt.CreateTodo(ctx, r)
}
func (s *notesStore) EditTodo(ctx context.Context, id string, edit db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error) {
	return s.rt.EditTodo(ctx, id, edit, updatedAt)
}
func (s *notesStore) DeleteTodo(ctx context.Context, id string) error {
	return s.rt.DeleteTodo(ctx, id)
}
func (s *notesStore) FailTodo(ctx context.Context, id, startError string, at time.Time, runs ...*db.TodoRun) (*db.TodoRow, error) {
	return s.rt.FailTodo(ctx, id, startError, at, runs...)
}
func (s *notesStore) RetryTodo(ctx context.Context, id string, at time.Time, _ ...time.Time) (*db.TodoRow, *db.TodoRun, error) {
	row, err := s.GetTodo(ctx, id)
	if err != nil || row == nil {
		return nil, nil, err
	}
	row.DoneAt, row.StartError, row.UpdatedAt = nil, "", at
	return row, nil, s.rt.CreateTodo(ctx, *row)
}
func (s *notesStore) LinkTodoAgentWithSource(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, runs ...*db.TodoRun) ([]string, error) {
	return s.rt.LinkTodoAgentWithSource(ctx, todoID, machineID, sessionID, title, cwd, agent, startError, source, via, linkedAt, runs...)
}
func (s *notesStore) LinkTodoAgentOfDoneTask(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, runs ...*db.TodoRun) ([]string, error) {
	return s.rt.LinkTodoAgentWithSource(ctx, todoID, machineID, sessionID, title, cwd, agent, startError, source, via, linkedAt, runs...)
}
func (s *notesStore) UpdateTodoAgentSnapshot(ctx context.Context, machineID, sessionID, title, startError string) error {
	return s.rt.UpdateTodoAgentSnapshot(ctx, machineID, sessionID, title, startError)
}
func (s *notesStore) InsertTodoDecision(ctx context.Context, r db.TodoDecisionRow) (bool, error) {
	return s.rt.InsertTodoDecision(ctx, r)
}
func (s *notesStore) ListTodoDecisions(ctx context.Context, todoID string, all bool) ([]db.TodoDecisionRow, error) {
	return s.rt.ListTodoDecisions(ctx, todoID, all)
}
func (s *notesStore) UnlinkTodoAgent(context.Context, string, string, string) error { return nil }
func (s *notesStore) PutTodoSupervision(_ context.Context, r db.TodoSupervisionRow) error {
	s.supMu.Lock()
	defer s.supMu.Unlock()
	s.supervision[r.TodoID] = r
	return nil
}
func (s *notesStore) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	s.supMu.Lock()
	defer s.supMu.Unlock()
	out := make([]db.TodoSupervisionRow, 0, len(s.supervision))
	for _, r := range s.supervision {
		out = append(out, r)
	}
	return out, nil
}
func (s *notesStore) SetTodoSource(context.Context, string, db.TodoSource) error { return nil }
func (s *notesStore) ClearTodoSourcePlan(context.Context, string) (bool, error)  { return false, nil }
func (s *notesStore) GetTodo(ctx context.Context, id string) (*db.TodoRow, error) {
	rows, _ := s.rt.ListTodos(ctx)
	for i := range rows {
		if rows[i].ID == id {
			r := rows[i]
			return &r, nil
		}
	}
	return nil, nil
}

type notesTestHub struct {
	roleBoundaryHub
	kbDir          string
	notesMu        sync.Mutex
	gitStatusCalls int
	offline        bool
	todosConfig    *assistantwire.TodosConfig
	turn           []proto.Item // the turn every conversation is in, none when its computer cannot tell
}

func (h *notesTestHub) Hello(ctx context.Context) (assistant.Hello, error) {
	hello, err := h.roleBoundaryHub.Hello(ctx)
	hello.Assistant.Machines = []string{"server"}
	hello.KB = &assistantwire.KBSettings{}
	if h.todosConfig != nil {
		hello.Todos = h.todosConfig
	}
	return hello, err
}

func (h *notesTestHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case assistantwire.DeviceDevicesList:
		return json.Marshal(map[string]any{"devices": []assistantwire.Device{
			{ID: "server", Name: "Server", Kind: "local", Home: "/home/server", Online: !h.offline, Reachable: !h.offline, ClaudeVersion: "2.1.0", BoundaryConstraints: true},
		}})
	case assistantwire.DeviceLaunchersList:
		return json.Marshal(map[string]any{"launchers": append([]proto.Launcher{
			{Name: "claude", Agent: "claude", Model: "claude-sonnet-4-6"},
			{Name: "isoline-claude", Agent: "claude", Model: "claude-opus-4-6"},
			{Name: "codex", Agent: "codex"},
			{Name: "agy", Agent: agentprompt.Antigravity, Source: "zshrc"},
		}, h.otherLaunchers...)})
	case proto.MethodGitStatus:
		h.notesMu.Lock()
		h.gitStatusCalls++
		h.notesMu.Unlock()
		return json.Marshal(proto.RepositoryIdentity{IsRepo: true, Origin: "https://example.com/org/widget.git"})
	case assistantwire.DeviceSessionItems:
		if len(h.turn) > 0 {
			return json.Marshal(proto.TurnOriginPage{Items: h.turn})
		}
	case "assistant.guest_prepare":
		return json.Marshal(map[string]any{"cwd": "/tmp/guest"})
	case "assistant.send":
		var params map[string]any
		_ = json.Unmarshal(p.Params, &params)
		sid, _ := params["new_session_id"].(string)
		if sid == "" {
			sid, _ = params["session_id"].(string)
		}
		if sid == "" {
			sid = "conv-auto"
		}
		sess := proto.Session{SessionID: sid, MachineID: p.Device, Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"}
		h.roleTestHub.mu.Lock()
		h.roleTestHub.sessions = append(h.roleTestHub.sessions, sess)
		h.roleTestHub.mu.Unlock()
		return json.Marshal(map[string]any{"session_id": sid, "session": sess})
	case assistantwire.DeviceSessionStart:
		var params map[string]any
		_ = json.Unmarshal(p.Params, &params)
		launcher, _ := params["launcher"].(string)
		if launcher == "" {
			launcher = "claude"
		}
		agent := "claude"
		switch launcher {
		case "codex":
			agent = "codex"
		case "agy":
			agent = agentprompt.Antigravity
		}
		h.roleBoundaryHub.mu.Lock()
		h.roleBoundaryHub.nextSeq++
		sid, refuse := fmt.Sprintf("notes-sess-%d", h.roleBoundaryHub.nextSeq), h.refuseStart
		h.roleBoundaryHub.mu.Unlock()
		if refuse != nil {
			if err := refuse(params); err != nil {
				return nil, err
			}
		}
		cwd, _ := params["cwd"].(string)
		if cwd == "" {
			cwd = "/code/app"
		}
		sess := proto.Session{
			SessionID: sid, MachineID: p.Device, Cwd: cwd, Launcher: launcher, Agent: agent, Status: proto.StatusWorking,
		}
		h.roleTestHub.mu.Lock()
		h.roleTestHub.sessions = append(h.roleTestHub.sessions, sess)
		h.roleTestHub.mu.Unlock()
		h.roleBoundaryHub.mu.Lock()
		h.roleBoundaryHub.starts = append(h.roleBoundaryHub.starts, params)
		ch := h.roleBoundaryHub.startCh
		h.roleBoundaryHub.mu.Unlock()
		if ch != nil {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
		return json.Marshal(map[string]any{"session": sess})
	}
	return h.roleBoundaryHub.DeviceCall(ctx, p)
}

func (h *notesTestHub) gitCalls() int {
	h.notesMu.Lock()
	defer h.notesMu.Unlock()
	return h.gitStatusCalls
}

func (h *notesTestHub) markSessionStopped(id string, lastText string) {
	h.roleTestHub.mu.Lock()
	defer h.roleTestHub.mu.Unlock()
	for i := range h.roleTestHub.sessions {
		if h.roleTestHub.sessions[i].SessionID == id {
			h.roleTestHub.sessions[i].Status = proto.StatusOffline
			h.roleTestHub.sessions[i].LastText = lastText
			h.roleTestHub.sessions[i].UpdatedAt = time.Now().UTC()
		}
	}
}

func seedNotesKB(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mustWrite := func(rel, body string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("topics/shared/agent-notes.md", "---\nagent_notes: {always: true}\n---\n# Shared\nSHARED_WORKING_RULE_51977: Always run targeted tests before reporting done.\n")
	mustWrite("projects/widget/agent-notes.md", "---\nagent_notes: {repos: [org/widget]}\n---\n# Widget\nWIDGET_PROJECT_RULE_51977: Keep widget handlers pure.\n")
	mustWrite("topics/deploy/agent-notes.md", "# Deploy\nDEPLOY_NAMED_RULE_51977: Verify zero-downtime migration order.\n")

	st, err := kb.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	e := &kb.Engine{Store: st, Owner: "Owner", Logf: func(string, ...any) {}}
	proj := &kb.Project{
		Slug:    "widget",
		Name:    "Widget",
		OneLine: "WIDGET_SLIM_OVERVIEW_51977: Core widget service.",
		Dirs:    []string{"server:/code/app"},
	}
	if err := st.PutProject(proj); err != nil {
		t.Fatal(err)
	}
	mustWrite("projects/widget/summary.md", "WIDGET_FULL_SUMMARY_51977: Detailed widget architecture notes.\n")
	if err := e.AppendProjectMemory("widget", kb.ProjectMemoryRecord{
		ID:           "out-001",
		Type:         kb.ProjectMemoryOutcome,
		Conclusion:   "FULL_OUTCOME_DETAIL_51977",
		Verification: kb.ProjectMemoryAccepted,
	}); err != nil {
		t.Fatal(err)
	}
	return dir
}

func newNotesService(t *testing.T, dispatchNotes, withDevices bool) (*assistant.Service, *notesStore, *notesTestHub) {
	t.Helper()
	ctx := context.Background()
	kbDir := seedNotesKB(t)
	hub := &notesTestHub{
		kbDir: kbDir,
		roleBoundaryHub: roleBoundaryHub{
			boundaryCapable: true,
			dispatchEnabled: true,
			startCh:         make(chan struct{}, 16),
		},
	}
	hub.setSessions([]proto.Session{
		{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
	})
	mem := &platformtest.MemStore{}
	on := true
	settings := assistant.Settings{
		MachineID: "server",
		Main:      "conv1",
		Features:  choicetest.Trial("collaboration_roles", on),
		Prompt:    standardPrompt(),
	}
	if dispatchNotes {
		settings.AgentNotesDispatch = &on
	}
	if err := mem.PutSetting(ctx, "assistant", settings); err != nil {
		t.Fatal(err)
	}
	roles := map[string]assistantwire.ModelTier{
		"codeinsight": {Launcher: "claude", DisplayName: "Code Insight", Readonly: true},
		"dev":         {Launcher: "isoline-claude", DisplayName: "Developer"},
		"review":      {Launcher: "claude", DisplayName: "Reviewer", Readonly: true},
		"codex_dev":   {Launcher: "codex", DisplayName: "Codex Dev"},
	}
	if err := mem.PutSetting(ctx, models.ModelProfilesKey, models.ModelProfiles{
		Revision: 1, Profiles: []assistantwire.ModelProfile{{ID: "test", Name: "Test", Tiers: roles}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "test"}); err != nil {
		t.Fatal(err)
	}
	entries := []proto.AssistantEntry{
		{
			ID:     "mem-widget-51977",
			Type:   proto.AssistantEntryTypeRule,
			Text:   "MEMORY_HANDOFF_WIDGET_CACHE_51977: Always flush widget cache keys after updating widget handlers.",
			Source: proto.AssistantEntrySource{Machine: "server"},
			Scope:  proto.AssistantEntryScope{Executor: "any", Machine: []string{"server"}},
			At:     time.Now().UTC(),
		},
	}
	st := newNotesStore(mem, entries)
	opts := assistant.Options{
		Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {},
		KB: &knowledge.Options{Dir: kbDir}, Modules: kernel.Builtin(), ID: "assistant",
	}
	if withDevices {
		opts.Devices = devices.New(devices.Options{})
	}
	svc := assistant.New(opts)
	return svc, st, hub
}

func startConversation(t *testing.T, svc *assistant.Service, p assistant.StartParams) {
	t.Helper()
	p.MachineID = "server"
	p.Text = "hi"
	if _, err := svc.Start(context.Background(), p); err != nil {
		t.Fatalf("Start(%s): %v", p.NewSessionID, err)
	}
}

func seedTodoDecision(t *testing.T, st *notesStore, todoID, choice string) {
	t.Helper()
	now := time.Now().UTC()
	if _, err := st.InsertTodoDecision(context.Background(), db.TodoDecisionRow{
		ID:        "dec-" + todoID,
		TodoID:    todoID,
		Question:  "Storage durability mode",
		Choice:    choice,
		Source:    db.DecisionManual,
		CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
}

func startTaskPlanHTTP(t *testing.T, svc *assistant.Service, planID string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/start", strings.NewReader(`{}`))
	req.Header.Set(assistantwire.ManagerHeader, "assistant")
	req.Header.Set(assistantwire.RoleHeader, "full")
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/task-plans/%s/start: status=%d body=%s", planID, w.Code, w.Body.String())
	}
}

func startPlanForPipeline(t *testing.T, svc *assistant.Service, hub *notesTestHub, convID string, task map[string]any, stages []map[string]any) (todoID string, stage0Prompt string, stage0Session string) {
	t.Helper()
	if _, ok := task["role"]; !ok {
		task["role"] = "worker"
	}
	if _, ok := task["done_when"]; !ok {
		task["done_when"] = []string{"Targeted tests pass"}
	}
	if _, ok := task["goal"]; !ok {
		task["goal"] = "Complete widget cache task"
	}
	task["role_pipeline"] = map[string]any{"enabled": true, "stages": stages}
	raw, _ := json.Marshal(map[string]any{"tasks": []any{task}})
	res := svc.Tool(context.Background(), assistant.ToolCall{Name: "task_plan", MachineID: "server", SessionID: convID, Arguments: raw})
	if res.IsError {
		t.Fatalf("task_plan: %s", toolResultText(res))
	}
	planID := rpPlanIDRe.FindString(toolResultText(res))
	if planID == "" {
		t.Fatalf("no plan id in task_plan output: %s", toolResultText(res))
	}
	beforeStarts := hub.startCount()
	startTaskPlanHTTP(t, svc, planID)
	hub.waitStarts(t, beforeStarts+1)
	stage0Session = fmt.Sprintf("notes-sess-%d", beforeStarts+1)
	waitLinkedSession(t, svc, &hub.roleBoundaryHub, stage0Session)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
	req.Header.Set(assistantwire.ManagerHeader, "assistant")
	req.Header.Set(assistantwire.RoleHeader, "full")
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, req)
	var body struct {
		Todos []struct {
			ID     string `json:"id"`
			PlanID string `json:"plan_id"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for _, td := range body.Todos {
		if td.PlanID == planID {
			todoID = td.ID
			break
		}
	}
	if todoID == "" {
		t.Fatalf("could not locate todo for plan %s: %s", planID, w.Body.String())
	}
	stage0Prompt, _ = hub.startAt(beforeStarts)["prompt"].(string)
	return todoID, stage0Prompt, stage0Session
}

func waitRecordedStage(t *testing.T, st *notesStore, hub *notesTestHub, sessionID string) {
	t.Helper()
	bch := hub.watchBroadcasts()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for !st.recordedStage(t, sessionID) {
		select {
		case <-bch:
		case <-timer.C:
			t.Fatalf("timed out waiting for recordedStage(%s) with Delivery==nil", sessionID)
		}
	}
}

func reportStageDone(t *testing.T, svc *assistant.Service, sessionID string, args map[string]any) {
	t.Helper()
	args["kind"] = "done"
	reportArgs, _ := json.Marshal(args)
	mcpReq, _ := json.Marshal(map[string]any{
		"session_id": sessionID,
		"name":       "report_to_supervisor",
		"args":       json.RawMessage(reportArgs),
		"assistant":  false,
	})
	rawOut, handled, err := svc.NodeRequest(context.Background(), "server", "mcp.call", mcpReq)
	if err != nil || !handled {
		t.Fatalf("report_to_supervisor(%s) NodeRequest: handled=%t err=%v", sessionID, handled, err)
	}
	res, ok := rawOut.(proto.ToolResult)
	if !ok || res.IsError {
		t.Fatalf("report_to_supervisor(%s): %#v", sessionID, rawOut)
	}
}

func TestRoleWorkerAgentNotesAndTaskContext(t *testing.T) {
	const misleadingContinue = "Continue in this session and workspace; do not open a new session."
	const newSessionWording = "Work in this session and workspace; do not open another session."

	t.Run("stage_advance_implement_review_and_rework", func(t *testing.T) {
		svc, st, hub := newNotesService(t, true, true)
		stages := []map[string]any{
			{"id": "investigate", "kind": "investigate", "role": "@codeinsight", "read_only": true, "prompt": "Investigate widget cache behavior", "contract": map[string]any{"artifact": true}},
			{"id": "implement", "kind": "implement", "role": "@dev", "prompt": "Implement widget cache fix", "contract": map[string]any{"commit": true}},
			{"id": "review", "kind": "review", "role": "@review", "read_only": true, "prompt": "Review widget cache commit", "contract": map[string]any{"commit": true, "verdict": true}},
		}
		task := map[string]any{
			"title":       "Fix widget cache handler",
			"prompt":      "Update widget cache handlers and add tests",
			"machine":     "server",
			"cwd":         "/code/app",
			"project":     "widget",
			"agent_notes": []string{"deploy"},
		}
		todoID, stage0Prompt, stage0Sess := startPlanForPipeline(t, svc, hub, "conv1", task, stages)
		if strings.Contains(stage0Prompt, misleadingContinue) {
			t.Fatalf("stage 0 new session contained misleading continue wording:\n%s", stage0Prompt)
		}
		if !strings.Contains(stage0Prompt, newSessionWording) {
			t.Fatalf("stage 0 new session missing new-session wording:\n%s", stage0Prompt)
		}
		seedTodoDecision(t, st, todoID, "SETTLED_DECISION_USE_WAL_51977")

		// Advance stage 0 (investigate) -> stage 1 (implement, writable): starts a new role worker.
		reportStageDone(t, svc, stage0Sess, map[string]any{"text": "Investigation complete", "artifact_ref": "findings.md", "findings": []any{}})
		hub.waitStarts(t, 2)
		implPrompt, _ := hub.startAt(1)["prompt"].(string)
		for _, want := range []string{
			"<persona-agent-notes>",
			"SHARED_WORKING_RULE_51977",
			"WIDGET_PROJECT_RULE_51977",
			"DEPLOY_NAMED_RULE_51977",
			"WIDGET_SLIM_OVERVIEW_51977",
			"Progressive project memory index",
			"SETTLED_DECISION_USE_WAL_51977",
			"MEMORY_HANDOFF_WIDGET_CACHE_51977",
			newSessionWording,
		} {
			if !strings.Contains(implPrompt, want) {
				t.Fatalf("implement stage worker missing %q:\n%s", want, implPrompt)
			}
		}
		for _, forbid := range []string{misleadingContinue, "FULL_OUTCOME_DETAIL_51977"} {
			if strings.Contains(implPrompt, forbid) {
				t.Fatalf("implement stage worker must not contain %q:\n%s", forbid, implPrompt)
			}
		}

		// Wait until implement session is linked and its stage binding is settled (Delivery == nil), then advance.
		waitLinkedSession(t, svc, &hub.roleBoundaryHub, "notes-sess-2")
		waitRecordedStage(t, st, hub, "notes-sess-2")
		head := strings.Repeat("a", 40)
		reportStageDone(t, svc, "notes-sess-2", map[string]any{"text": "Implementation ready", "head": head, "findings": []any{}})
		hub.waitStarts(t, 3)
		reviewPrompt, _ := hub.startAt(2)["prompt"].(string)
		for _, want := range []string{
			"<persona-agent-notes>",
			"SHARED_WORKING_RULE_51977",
			"WIDGET_PROJECT_RULE_51977",
			"DEPLOY_NAMED_RULE_51977",
			newSessionWording,
		} {
			if !strings.Contains(reviewPrompt, want) {
				t.Fatalf("review stage worker missing %q:\n%s", want, reviewPrompt)
			}
		}
		for _, forbid := range []string{
			misleadingContinue,
			"WIDGET_SLIM_OVERVIEW_51977",
			"Progressive project memory index",
			"SETTLED_DECISION_USE_WAL_51977",
			"MEMORY_HANDOFF_WIDGET_CACHE_51977",
		} {
			if strings.Contains(reviewPrompt, forbid) {
				t.Fatalf("readonly review stage worker must not contain narrative context %q:\n%s", forbid, reviewPrompt)
			}
		}

		// Stop the implement session so rework spawns a fresh worker for stage 1.
		hub.markSessionStopped("notes-sess-2", "finished round 1")
		waitLinkedSession(t, svc, &hub.roleBoundaryHub, "notes-sess-3")
		waitRecordedStage(t, st, hub, "notes-sess-3")
		reportStageDone(t, svc, "notes-sess-3", map[string]any{
			"text":     "Please fix cache flush ordering",
			"head":     head,
			"verdict":  "changes",
			"findings": []any{},
		})
		hub.waitStarts(t, 4)
		reworkPrompt, _ := hub.startAt(3)["prompt"].(string)
		for _, want := range []string{
			"<persona-agent-notes>",
			"SHARED_WORKING_RULE_51977",
			"DEPLOY_NAMED_RULE_51977",
			"WIDGET_SLIM_OVERVIEW_51977",
			"SETTLED_DECISION_USE_WAL_51977",
			"MEMORY_HANDOFF_WIDGET_CACHE_51977",
			newSessionWording,
		} {
			if !strings.Contains(reworkPrompt, want) {
				t.Fatalf("rework worker missing %q:\n%s", want, reworkPrompt)
			}
		}
		if strings.Contains(reworkPrompt, misleadingContinue) {
			t.Fatalf("rework new worker contained misleading continue wording:\n%s", reworkPrompt)
		}
	})

	t.Run("stage_advance_implement_respects_skip_project_memory", func(t *testing.T) {
		svc, st, hub := newNotesService(t, true, true)
		stages := []map[string]any{
			{"id": "investigate", "kind": "investigate", "role": "@codeinsight", "read_only": true, "prompt": "Investigate widget cache", "contract": map[string]any{"artifact": true}},
			{"id": "implement", "kind": "implement", "role": "@dev", "prompt": "Implement widget fix", "contract": map[string]any{"commit": true}},
		}
		task := map[string]any{
			"title":               "Fix widget cache handler",
			"prompt":              "Update widget cache handlers",
			"machine":             "server",
			"cwd":                 "/code/app",
			"project":             "widget",
			"skip_project_memory": true,
		}
		todoID, _, stage0Sess := startPlanForPipeline(t, svc, hub, "conv1", task, stages)
		seedTodoDecision(t, st, todoID, "SETTLED_DECISION_USE_WAL_51977")

		reportStageDone(t, svc, stage0Sess, map[string]any{"text": "Done", "artifact_ref": "findings.md", "findings": []any{}})
		hub.waitStarts(t, 2)
		implPrompt, _ := hub.startAt(1)["prompt"].(string)
		if !strings.Contains(implPrompt, "<persona-agent-notes>") || !strings.Contains(implPrompt, "SETTLED_DECISION_USE_WAL_51977") {
			t.Fatalf("implement stage with skip_project_memory still needs notes and decisions:\n%s", implPrompt)
		}
		if strings.Contains(implPrompt, "WIDGET_SLIM_OVERVIEW_51977") || strings.Contains(implPrompt, "Progressive project memory index") {
			t.Fatalf("implement stage ignored skip_project_memory:\n%s", implPrompt)
		}
	})

	t.Run("parallel_verify_seats_get_notes_without_narrative_context", func(t *testing.T) {
		svc, st, hub := newNotesService(t, true, true)
		stages := []map[string]any{
			{"id": "implement", "kind": "implement", "role": "@dev", "prompt": "Implement widget fix", "contract": map[string]any{"commit": true}},
			{"id": "verify", "kind": "verify", "role": "@review", "parallel_roles": []string{"@review", "@codeinsight"}, "read_only": true, "prompt": "Verify widget fix", "contract": map[string]any{"commit": true, "verdict": true}},
		}
		task := map[string]any{
			"title":       "Fix widget cache handler",
			"prompt":      "Update widget cache handlers",
			"machine":     "server",
			"cwd":         "/code/app",
			"project":     "widget",
			"agent_notes": []string{"deploy"},
		}
		todoID, _, stage0Sess := startPlanForPipeline(t, svc, hub, "conv1", task, stages)
		seedTodoDecision(t, st, todoID, "SETTLED_DECISION_USE_WAL_51977")

		reportStageDone(t, svc, stage0Sess, map[string]any{"text": "Ready for parallel verify", "head": strings.Repeat("b", 40)})
		hub.waitStarts(t, 3)
		for _, idx := range []int{1, 2} {
			seatPrompt, _ := hub.startAt(idx)["prompt"].(string)
			for _, want := range []string{"<persona-agent-notes>", "SHARED_WORKING_RULE_51977", "DEPLOY_NAMED_RULE_51977"} {
				if !strings.Contains(seatPrompt, want) {
					t.Fatalf("parallel seat %d missing %q:\n%s", idx, want, seatPrompt)
				}
			}
			for _, forbid := range []string{"WIDGET_SLIM_OVERVIEW_51977", "SETTLED_DECISION_USE_WAL_51977", "MEMORY_HANDOFF_WIDGET_CACHE_51977"} {
				if strings.Contains(seatPrompt, forbid) {
					t.Fatalf("parallel seat %d must not carry narrative context %q:\n%s", idx, forbid, seatPrompt)
				}
			}
		}
	})

	t.Run("reused_todo_stage0_gets_notes_and_context", func(t *testing.T) {
		svc, st, hub := newNotesService(t, true, false)
		todoID := createReviewTodo(t, svc, "Fix widget cache handler")
		seedTodoDecision(t, st, todoID, "SETTLED_DECISION_USE_WAL_51977")
		hub.roleTestHub.mu.Lock()
		hub.roleTestHub.sessions = append(hub.roleTestHub.sessions, proto.Session{
			SessionID: "prior-claude", MachineID: "server", Cwd: "/code/app", Agent: "claude", Launcher: "claude", Status: proto.StatusIdle,
		})
		hub.roleTestHub.mu.Unlock()
		linkReviewAgent(t, svc, todoID, "server", "prior-claude")

		body := `{"stages":[{"id":"implement","kind":"implement","role":"@codex_dev","prompt":"Implement widget cache fix","contract":{"commit":true}}]}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+todoID+"/pipeline", strings.NewReader(body))
		req.Header.Set(assistantwire.ManagerHeader, "assistant")
		req.Header.Set(assistantwire.RoleHeader, "full")
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, req)
		if w.Code != http.StatusOK && w.Code != http.StatusCreated {
			t.Fatalf("POST /pipeline: status=%d body=%s", w.Code, w.Body.String())
		}
		hub.waitStarts(t, 1)
		stage0Prompt, _ := hub.startAt(0)["prompt"].(string)
		for _, want := range []string{
			"<persona-agent-notes>",
			"SHARED_WORKING_RULE_51977",
			"WIDGET_SLIM_OVERVIEW_51977",
			"SETTLED_DECISION_USE_WAL_51977",
			"MEMORY_HANDOFF_WIDGET_CACHE_51977",
			newSessionWording,
		} {
			if !strings.Contains(stage0Prompt, want) {
				t.Fatalf("reused-todo stage-0 worker missing %q:\n%s", want, stage0Prompt)
			}
		}
		if strings.Contains(stage0Prompt, misleadingContinue) {
			t.Fatalf("reused-todo stage-0 worker contained misleading continue wording:\n%s", stage0Prompt)
		}
	})

	t.Run("stage0_readonly_review_gets_notes_without_narrative_context", func(t *testing.T) {
		svc, _, hub := newNotesService(t, true, true)
		stages := []map[string]any{
			{"id": "review", "kind": "review", "role": "@review", "read_only": true, "prompt": "Review widget changes directly", "contract": map[string]any{"verdict": true}},
		}
		task := map[string]any{
			"title":       "Review widget cache handler",
			"prompt":      "Review widget cache handlers",
			"goal":        "Review widget cache handlers",
			"readonly":    true,
			"machine":     "server",
			"cwd":         "/code/app",
			"project":     "widget",
			"agent_notes": []string{"deploy"},
		}
		_, stage0Prompt, _ := startPlanForPipeline(t, svc, hub, "conv1", task, stages)
		for _, want := range []string{
			"<persona-agent-notes>",
			"SHARED_WORKING_RULE_51977",
			"WIDGET_PROJECT_RULE_51977",
			"DEPLOY_NAMED_RULE_51977",
			newSessionWording,
		} {
			if !strings.Contains(stage0Prompt, want) {
				t.Fatalf("stage-0 readonly review worker missing %q:\n%s", want, stage0Prompt)
			}
		}
		for _, forbid := range []string{
			misleadingContinue,
			"WIDGET_SLIM_OVERVIEW_51977",
			"WIDGET_FULL_SUMMARY_51977",
			"FULL_OUTCOME_DETAIL_51977",
			"MEMORY_HANDOFF_WIDGET_CACHE_51977",
		} {
			if strings.Contains(stage0Prompt, forbid) {
				t.Fatalf("stage-0 readonly review worker must not contain narrative context %q:\n%s", forbid, stage0Prompt)
			}
		}
	})

	t.Run("task_plan_reused_todo_stage0_inherits_plan_notes_and_skip_project_memory", func(t *testing.T) {
		svc, st, hub := newNotesService(t, true, false)
		todoID := createReviewTodo(t, svc, "Fix widget cache handler")
		seedTodoDecision(t, st, todoID, "SETTLED_DECISION_USE_WAL_51977")
		hub.roleTestHub.mu.Lock()
		hub.roleTestHub.sessions = append(hub.roleTestHub.sessions, proto.Session{
			SessionID: "prior-claude", MachineID: "server", Cwd: "/code/app", Agent: "claude", Launcher: "claude", Status: proto.StatusOffline,
		})
		hub.roleTestHub.mu.Unlock()
		linkReviewAgent(t, svc, todoID, "server", "prior-claude")

		task := map[string]any{
			"todo_id":             todoID,
			"title":               "Fix widget cache handler",
			"prompt":              "Implement widget cache fix on reused todo",
			"role":                "worker",
			"done_when":           []string{"Targeted tests pass"},
			"machine":             "server",
			"cwd":                 "/code/app",
			"project":             "widget",
			"agent_notes":         []string{"deploy"},
			"skip_project_memory": true,
			"role_pipeline": map[string]any{
				"enabled": true,
				"stages": []map[string]any{
					{"id": "implement", "kind": "implement", "role": "@codex_dev", "prompt": "Implement widget cache fix", "contract": map[string]any{"commit": true}},
				},
			},
		}
		raw, _ := json.Marshal(map[string]any{"tasks": []any{task}})
		res := svc.Tool(context.Background(), assistant.ToolCall{Name: "task_plan", MachineID: "server", SessionID: "conv1", Arguments: raw})
		if res.IsError {
			t.Fatalf("task_plan reuse todo: %s", toolResultText(res))
		}
		planID := rpPlanIDRe.FindString(toolResultText(res))
		startTaskPlanHTTP(t, svc, planID)
		hub.waitStarts(t, 1)
		// Locate the codex_dev stage-0 worker started via startRoleWorker.
		var stage0Prompt string
		for i := 0; i < hub.startCount(); i++ {
			if launcher, _ := hub.startAt(i)["launcher"].(string); launcher == "codex" {
				stage0Prompt, _ = hub.startAt(i)["prompt"].(string)
				break
			}
		}
		if stage0Prompt == "" {
			hub.waitStarts(t, 2)
			for i := 0; i < hub.startCount(); i++ {
				if launcher, _ := hub.startAt(i)["launcher"].(string); launcher == "codex" {
					stage0Prompt, _ = hub.startAt(i)["prompt"].(string)
					break
				}
			}
		}
		if stage0Prompt == "" {
			t.Fatalf("expected codex stage-0 role worker start, got %d starts", hub.startCount())
		}
		for _, want := range []string{
			"<persona-agent-notes>",
			"SHARED_WORKING_RULE_51977",
			"DEPLOY_NAMED_RULE_51977",
			"SETTLED_DECISION_USE_WAL_51977",
			newSessionWording,
		} {
			if !strings.Contains(stage0Prompt, want) {
				t.Fatalf("task_plan reused-todo stage-0 worker missing %q:\n%s", want, stage0Prompt)
			}
		}
		for _, forbid := range []string{misleadingContinue, "WIDGET_SLIM_OVERVIEW_51977", "Progressive project memory index"} {
			if strings.Contains(stage0Prompt, forbid) {
				t.Fatalf("task_plan reused-todo stage-0 worker ignored skip_project_memory or wording (%q):\n%s", forbid, stage0Prompt)
			}
		}
	})

	t.Run("guest_plain_writable_stage_gets_no_notes_or_narrative_context", func(t *testing.T) {
		svc, st, hub := newNotesService(t, true, true)
		guest := assistant.StartParams{
			NewSessionID: "guest-write-conv",
			Origin:       conversationhistory.OriginChannel,
			OriginRef:    "larkx",
			GuestTools:   []string{"task_create", "task_plan", "report_to_supervisor"},
		}
		startConversation(t, svc, guest)
		stages := []map[string]any{
			{"id": "investigate", "kind": "investigate", "role": "@codeinsight", "read_only": true, "prompt": "Investigate widget cache", "contract": map[string]any{"artifact": true}},
			{"id": "implement", "kind": "implement", "role": "@dev", "prompt": "Implement widget cache fix", "contract": map[string]any{"commit": true}},
		}
		task := map[string]any{
			"title":       "Fix widget cache handler",
			"prompt":      "Update widget cache handlers",
			"machine":     "server",
			"cwd":         "/code/app",
			"project":     "widget",
			"agent_notes": []string{"deploy"},
		}
		todoID, stage0Prompt, stage0Sess := startPlanForPipeline(t, svc, hub, guest.NewSessionID, task, stages)
		seedTodoDecision(t, st, todoID, "SETTLED_DECISION_USE_WAL_51977")
		reportStageDone(t, svc, stage0Sess, map[string]any{"text": "Done", "artifact_ref": "findings.md", "findings": []any{}})
		hub.waitStarts(t, 2)
		implPrompt, _ := hub.startAt(1)["prompt"].(string)
		for _, forbid := range []string{
			"<persona-agent-notes>",
			"SHARED_WORKING_RULE_51977",
			"DEPLOY_NAMED_RULE_51977",
			"WIDGET_SLIM_OVERVIEW_51977",
			"WIDGET_FULL_SUMMARY_51977",
			"SETTLED_DECISION_USE_WAL_51977",
			"MEMORY_HANDOFF_WIDGET_CACHE_51977",
		} {
			if strings.Contains(stage0Prompt, forbid) {
				t.Fatalf("guest stage 0 leaked %q:\n%s", forbid, stage0Prompt)
			}
			if strings.Contains(implPrompt, forbid) {
				t.Fatalf("guest writable implement stage leaked %q:\n%s", forbid, implPrompt)
			}
		}
	})

	t.Run("stage0_writable_pipeline_defaults_to_slim_and_honors_explicit_full_mode", func(t *testing.T) {
		svc, _, hub := newNotesService(t, true, true)
		stages := []map[string]any{
			{"id": "implement", "kind": "implement", "role": "@dev", "prompt": "Implement widget fix", "contract": map[string]any{"commit": true}},
		}
		defaultTask := map[string]any{
			"title":   "Writable stage 0 default slim",
			"prompt":  "Update widget cache handlers",
			"machine": "server",
			"cwd":     "/code/app",
			"project": "widget",
		}
		_, defaultPrompt, _ := startPlanForPipeline(t, svc, hub, "conv1", defaultTask, stages)
		if !strings.Contains(defaultPrompt, "WIDGET_SLIM_OVERVIEW_51977") || !strings.Contains(defaultPrompt, "Progressive project memory index") {
			t.Fatalf("writable stage-0 pipeline should default to slim project index:\n%s", defaultPrompt)
		}
		if strings.Contains(defaultPrompt, "FULL_OUTCOME_DETAIL_51977") {
			t.Fatalf("writable stage-0 default slim must not dump full outcomes:\n%s", defaultPrompt)
		}

		fullTask := map[string]any{
			"title":               "Writable stage 0 explicit full",
			"prompt":              "Update widget cache handlers",
			"machine":             "server",
			"cwd":                 "/code/app",
			"project":             "widget",
			"project_memory_mode": "full",
		}
		_, fullPrompt, _ := startPlanForPipeline(t, svc, hub, "conv1", fullTask, stages)
		if !strings.Contains(fullPrompt, "FULL_OUTCOME_DETAIL_51977") {
			t.Fatalf("writable stage-0 with project_memory_mode=full should include full outcomes:\n%s", fullPrompt)
		}
	})

	t.Run("reused_todo_without_active_agent_stage0_readonly_review_filters_background", func(t *testing.T) {
		svc, st, hub := newNotesService(t, true, false)
		todoID := createReviewTodo(t, svc, "Review widget cache handler")
		seedTodoDecision(t, st, todoID, "SETTLED_DECISION_USE_WAL_51977")

		task := map[string]any{
			"todo_id":     todoID,
			"title":       "Review widget cache handler",
			"prompt":      "Review widget cache handlers",
			"goal":        "Review widget cache handlers",
			"role":        "worker",
			"readonly":    true,
			"machine":     "server",
			"cwd":         "/code/app",
			"project":     "widget",
			"agent_notes": []string{"deploy"},
			"role_pipeline": map[string]any{
				"enabled": true,
				"stages": []map[string]any{
					{"id": "review", "kind": "review", "role": "@review", "read_only": true, "prompt": "Review widget changes", "contract": map[string]any{"verdict": true}},
				},
			},
		}
		raw, _ := json.Marshal(map[string]any{"tasks": []any{task}})
		res := svc.Tool(context.Background(), assistant.ToolCall{Name: "task_plan", MachineID: "server", SessionID: "conv1", Arguments: raw})
		if res.IsError {
			t.Fatalf("task_plan reuse unlinked todo: %s", toolResultText(res))
		}
		planID := rpPlanIDRe.FindString(toolResultText(res))
		startTaskPlanHTTP(t, svc, planID)
		hub.waitStarts(t, 1)
		stage0Prompt, _ := hub.startAt(0)["prompt"].(string)
		for _, want := range []string{"<persona-agent-notes>", "SHARED_WORKING_RULE_51977", "DEPLOY_NAMED_RULE_51977"} {
			if !strings.Contains(stage0Prompt, want) {
				t.Fatalf("reused unlinked todo stage-0 readonly review missing %q:\n%s", want, stage0Prompt)
			}
		}
		for _, forbid := range []string{"WIDGET_SLIM_OVERVIEW_51977", "WIDGET_FULL_SUMMARY_51977", "SETTLED_DECISION_USE_WAL_51977", "MEMORY_HANDOFF_WIDGET_CACHE_51977"} {
			if strings.Contains(stage0Prompt, forbid) {
				t.Fatalf("reused unlinked todo stage-0 readonly review leaked %q:\n%s", forbid, stage0Prompt)
			}
		}
	})

	t.Run("direct_agent_start_pipeline_owner_and_readonly_review_isolation", func(t *testing.T) {
		svc, _, hub := newNotesService(t, true, false)
		// Standalone Visitor: true (no DMVisitor) calling agent_start with no todo_id must get neither notes nor project context.
		startConversation(t, svc, assistant.StartParams{
			NewSessionID: "visit-flag-direct",
			Origin:       conversationhistory.OriginChannel,
			OriginRef:    "larkx",
			Visitor:      true,
		})
		visitorArgs, _ := json.Marshal(map[string]any{
			"machine": "server", "cwd": "/code/app", "prompt": "Inspect widget code", "launcher": "claude",
			"role_pipeline": map[string]any{
				"enabled": true,
				"stages":  []map[string]any{{"id": "design", "kind": "design", "role": "@dev", "prompt": "Inspect widget code"}},
			},
		})
		if res := svc.Tool(context.Background(), assistant.ToolCall{Name: "agent_start", MachineID: "server", SessionID: "visit-flag-direct", Arguments: visitorArgs}); res.IsError {
			t.Fatalf("visitor agent_start: %s", toolResultText(res))
		}
		hub.waitStarts(t, 1)
		vPrompt, _ := hub.startAt(0)["prompt"].(string)
		for _, forbid := range []string{"<persona-agent-notes>", "SHARED_WORKING_RULE_51977", "WIDGET_SLIM_OVERVIEW_51977", "WIDGET_FULL_SUMMARY_51977"} {
			if strings.Contains(vPrompt, forbid) {
				t.Fatalf("standalone visitor direct agent_start leaked %q:\n%s", forbid, vPrompt)
			}
		}

		// Owner calling direct agent_start with a read-only review stage 0 gets <persona-agent-notes> but no project context.
		ownerArgs, _ := json.Marshal(map[string]any{
			"machine": "server", "cwd": "/code/app", "prompt": "Review widget changes", "launcher": "claude", "agent_notes": []string{"deploy"},
			"role_pipeline": map[string]any{
				"enabled": true,
				"stages":  []map[string]any{{"id": "review", "kind": "review", "role": "@review", "read_only": true, "prompt": "Review widget changes", "contract": map[string]any{"verdict": true}}},
			},
		})
		if res := svc.Tool(context.Background(), assistant.ToolCall{Name: "agent_start", MachineID: "server", SessionID: "conv1", Arguments: ownerArgs}); res.IsError {
			t.Fatalf("owner direct agent_start review: %s", toolResultText(res))
		}
		hub.waitStarts(t, 2)
		oPrompt, _ := hub.startAt(1)["prompt"].(string)
		for _, want := range []string{"<persona-agent-notes>", "SHARED_WORKING_RULE_51977", "DEPLOY_NAMED_RULE_51977"} {
			if !strings.Contains(oPrompt, want) {
				t.Fatalf("owner direct agent_start review missing %q:\n%s", want, oPrompt)
			}
		}
		for _, forbid := range []string{"WIDGET_SLIM_OVERVIEW_51977", "WIDGET_FULL_SUMMARY_51977", "FULL_OUTCOME_DETAIL_51977"} {
			if strings.Contains(oPrompt, forbid) {
				t.Fatalf("owner direct agent_start readonly review leaked project context %q:\n%s", forbid, oPrompt)
			}
		}
	})

	t.Run("guest_and_visitor_role_workers_get_no_owner_notes_or_context", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			origin assistant.StartParams
		}{
			{
				name: "guest_session",
				origin: assistant.StartParams{
					NewSessionID: "guest-conv",
					Origin:       conversationhistory.OriginChannel,
					OriginRef:    "larkx",
					GuestTools:   []string{"task_create", "task_plan", "report_to_supervisor"},
				},
			},
			{
				name: "visitor_dm",
				origin: assistant.StartParams{
					NewSessionID: "visit-conv",
					Origin:       conversationhistory.OriginChannel,
					OriginRef:    "larkx",
					Visitor:      true,
					DMVisitor:    "visit-conv",
				},
			},
			{
				name: "visitor_flag_only",
				origin: assistant.StartParams{
					NewSessionID: "visit-flag-conv",
					Origin:       conversationhistory.OriginChannel,
					OriginRef:    "larkx",
					Visitor:      true,
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				svc, _, hub := newNotesService(t, true, true)
				startConversation(t, svc, tc.origin)
				stages := []map[string]any{
					{"id": "investigate", "kind": "investigate", "role": "@codeinsight", "read_only": true, "prompt": "Investigate widget cache", "contract": map[string]any{"artifact": true}},
					{"id": "review", "kind": "review", "role": "@review", "read_only": true, "prompt": "Review widget findings", "contract": map[string]any{"verdict": true}},
				}
				task := map[string]any{
					"title":       "Fix widget cache handler",
					"prompt":      "Inspect widget cache handlers",
					"goal":        "Inspect widget cache handlers",
					"machine":     "server",
					"cwd":         "/code/app",
					"readonly":    true,
					"agent_notes": []string{"deploy"},
				}
				_, stage0Prompt, stage0Sess := startPlanForPipeline(t, svc, hub, tc.origin.NewSessionID, task, stages)
				reportStageDone(t, svc, stage0Sess, map[string]any{"text": "Done", "artifact_ref": "findings.md", "findings": []any{}})
				hub.waitStarts(t, 2)
				stage1Prompt, _ := hub.startAt(1)["prompt"].(string)
				for _, forbid := range []string{"<persona-agent-notes>", "SHARED_WORKING_RULE_51977", "DEPLOY_NAMED_RULE_51977"} {
					if strings.Contains(stage0Prompt, forbid) {
						t.Fatalf("%s stage 0 leaked owner notes %q:\n%s", tc.name, forbid, stage0Prompt)
					}
				}
				for _, forbid := range []string{"<persona-agent-notes>", "SHARED_WORKING_RULE_51977", "DEPLOY_NAMED_RULE_51977", "WIDGET_SLIM_OVERVIEW_51977", "MEMORY_HANDOFF_WIDGET_CACHE_51977"} {
					if strings.Contains(stage1Prompt, forbid) {
						t.Fatalf("%s stage 1 role worker leaked owner data %q:\n%s", tc.name, forbid, stage1Prompt)
					}
				}
			})
		}
	})
}

func TestTaskSuccessorAgentNotes(t *testing.T) {
	sendTodoMessage := func(t *testing.T, svc *assistant.Service, convID, todoID, text string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"todo_id": todoID, "text": text})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/"+convID+"/route", strings.NewReader(string(raw)))
		req.Header.Set(assistantwire.ManagerHeader, "assistant")
		req.Header.Set(assistantwire.RoleHeader, "full")
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("POST /conversations/%s/route (todo=%s): status=%d body=%s", convID, todoID, w.Code, w.Body.String())
		}
	}

	t.Run("owner_gets_agent_notes_and_confirmed_named_notes", func(t *testing.T) {
		svc, st, hub := newNotesService(t, true, false)
		task := map[string]any{
			"title":       "Widget successor task",
			"prompt":      "Initial work on widget",
			"role":        "worker",
			"done_when":   []string{"Targeted tests pass"},
			"machine":     "server",
			"cwd":         "/code/app",
			"project":     "widget",
			"agent_notes": []string{"deploy"},
		}
		raw, _ := json.Marshal(map[string]any{"tasks": []any{task}})
		res := svc.Tool(context.Background(), assistant.ToolCall{Name: "task_plan", MachineID: "server", SessionID: "conv1", Arguments: raw})
		if res.IsError {
			t.Fatalf("task_plan: %s", toolResultText(res))
		}
		planID := rpPlanIDRe.FindString(toolResultText(res))
		startTaskPlanHTTP(t, svc, planID)
		hub.waitStarts(t, 1)
		waitLinkedSession(t, svc, &hub.roleBoundaryHub, "notes-sess-1")
		req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
		req.Header.Set(assistantwire.ManagerHeader, "assistant")
		req.Header.Set(assistantwire.RoleHeader, "full")
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, req)
		var list struct {
			Todos []struct {
				ID     string `json:"id"`
				PlanID string `json:"plan_id"`
			} `json:"todos"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		var todoID string
		for _, td := range list.Todos {
			if td.PlanID == planID {
				todoID = td.ID
				break
			}
		}
		if todoID == "" {
			t.Fatalf("todo for plan %s not found", planID)
		}
		seedTodoDecision(t, st, todoID, "SETTLED_DECISION_USE_WAL_51977")
		hub.markSessionStopped("notes-sess-1", "completed initial pass")

		sendTodoMessage(t, svc, "conv1", todoID, "Please follow up with edge cases")
		hub.waitStarts(t, 2)
		succPrompt, _ := hub.startAt(1)["prompt"].(string)
		for _, want := range []string{
			"<persona-agent-notes>",
			"SHARED_WORKING_RULE_51977",
			"WIDGET_PROJECT_RULE_51977",
			"DEPLOY_NAMED_RULE_51977",
			"SETTLED_DECISION_USE_WAL_51977",
			"Please follow up with edge cases",
		} {
			if !strings.Contains(succPrompt, want) {
				t.Fatalf("task successor missing %q:\n%s", want, succPrompt)
			}
		}
	})

	t.Run("antigravity_workflow_command_stays_first_with_agent_notes", func(t *testing.T) {
		svc, _, hub := newNotesService(t, true, false)
		todoID := createReviewTodo(t, svc, "Agy successor task")
		hub.roleTestHub.mu.Lock()
		hub.roleTestHub.sessions = append(hub.roleTestHub.sessions, proto.Session{
			SessionID: "stopped-agy", MachineID: "server", Cwd: "/code/app",
			Agent: agentprompt.Antigravity, Launcher: "agy",
			Status: proto.StatusOffline, LastText: "prior reply", UpdatedAt: time.Now().UTC(),
		})
		hub.roleTestHub.mu.Unlock()
		linkReviewAgent(t, svc, todoID, "server", "stopped-agy")

		sendTodoMessage(t, svc, "conv1", todoID, "/goal finish it\nkeep the body")
		hub.waitStarts(t, 1)
		succPrompt, _ := hub.startAt(0)["prompt"].(string)
		if !strings.HasPrefix(succPrompt, "/goal finish it\n") {
			t.Fatalf("antigravity successor must keep workflow command at byte 0:\n%s", succPrompt)
		}
		if !strings.Contains(succPrompt, "<persona-agent-notes>") || !strings.Contains(succPrompt, "SHARED_WORKING_RULE_51977") {
			t.Fatalf("antigravity successor missing agent notes:\n%s", succPrompt)
		}
	})

	t.Run("dispatch_disabled_skips_agent_notes_and_git_probe", func(t *testing.T) {
		svc, _, hub := newNotesService(t, false, false)
		todoID := createReviewTodo(t, svc, "Disabled notes successor")
		hub.roleTestHub.mu.Lock()
		hub.roleTestHub.sessions = append(hub.roleTestHub.sessions, proto.Session{
			SessionID: "stopped-1", MachineID: "server", Cwd: "/code/app",
			Agent: "claude", Launcher: "claude",
			Status: proto.StatusOffline, LastText: "prior reply", UpdatedAt: time.Now().UTC(),
		})
		hub.roleTestHub.mu.Unlock()
		linkReviewAgent(t, svc, todoID, "server", "stopped-1")

		sendTodoMessage(t, svc, "conv1", todoID, "Continue work")
		hub.waitStarts(t, 1)
		succPrompt, _ := hub.startAt(0)["prompt"].(string)
		if strings.Contains(succPrompt, "<persona-agent-notes>") {
			t.Fatalf("disabled agent_notes_dispatch should not inject notes:\n%s", succPrompt)
		}
		if calls := hub.gitCalls(); calls != 0 {
			t.Fatalf("disabled agent_notes_dispatch ran %d git.status probes, want 0", calls)
		}
	})

	t.Run("guest_and_visitor_successors_do_not_get_agent_notes", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			origin assistant.StartParams
		}{
			{
				name: "guest_session",
				origin: assistant.StartParams{
					NewSessionID: "guest-succ",
					Origin:       conversationhistory.OriginChannel,
					OriginRef:    "larkx",
					GuestTools:   []string{"task_create", "task_plan"},
				},
			},
			{
				name: "visitor_dm",
				origin: assistant.StartParams{
					NewSessionID: "visit-succ",
					Origin:       conversationhistory.OriginChannel,
					OriginRef:    "larkx",
					Visitor:      true,
					DMVisitor:    "visit-succ",
				},
			},
			{
				name: "visitor_flag_only",
				origin: assistant.StartParams{
					NewSessionID: "visit-flag-succ",
					Origin:       conversationhistory.OriginChannel,
					OriginRef:    "larkx",
					Visitor:      true,
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				svc, st, hub := newNotesService(t, true, false)
				startConversation(t, svc, tc.origin)
				raw, _ := json.Marshal(map[string]any{"title": "External task"})
				res := svc.Tool(context.Background(), assistant.ToolCall{Name: "task_create", MachineID: "server", SessionID: tc.origin.NewSessionID, Arguments: raw})
				if res.IsError {
					t.Fatalf("task_create: %s", toolResultText(res))
				}
				var out struct {
					Task struct {
						ID string `json:"id"`
					} `json:"task"`
				}
				if err := json.Unmarshal([]byte(toolResultText(res)), &out); err != nil {
					t.Fatal(err)
				}
				seedTodoDecision(t, st, out.Task.ID, "SETTLED_DECISION_USE_WAL_51977")
				hub.roleTestHub.mu.Lock()
				hub.roleTestHub.sessions = append(hub.roleTestHub.sessions, proto.Session{
					SessionID: "stopped-ext", MachineID: "server", Cwd: "/code/app",
					Agent: "claude", Launcher: "claude",
					Status: proto.StatusOffline, LastText: "prior reply", UpdatedAt: time.Now().UTC(),
				})
				hub.roleTestHub.mu.Unlock()
				linkReviewAgent(t, svc, out.Task.ID, "server", "stopped-ext")

				sendTodoMessage(t, svc, tc.origin.NewSessionID, out.Task.ID, "Follow up")
				hub.waitStarts(t, 1)
				succPrompt, _ := hub.startAt(0)["prompt"].(string)
				for _, forbid := range []string{"<persona-agent-notes>", "SHARED_WORKING_RULE_51977", "SETTLED_DECISION_USE_WAL_51977"} {
					if strings.Contains(succPrompt, forbid) {
						t.Fatalf("%s successor leaked owner data %q:\n%s", tc.name, forbid, succPrompt)
					}
				}
			})
		}
	})

	reloadNotesService := func(st *notesStore, hub *notesTestHub) *assistant.Service {
		return assistant.New(assistant.Options{
			Hub: hub, Store: func() assistant.Store { return st }, Logf: func(string, ...any) {},
			KB: &knowledge.Options{Dir: hub.kbDir}, Modules: kernel.Builtin(), ID: "assistant",
		})
	}
	closeTodoInStore := func(t *testing.T, st *notesStore, todoID, doneBy, startErr, supervisionState string) {
		t.Helper()
		row, err := st.GetTodo(context.Background(), todoID)
		if err != nil || row == nil {
			t.Fatalf("GetTodo(%s): row=%v err=%v", todoID, row, err)
		}
		closedAt := time.Now().UTC().Add(-time.Minute)
		row.DoneAt = &closedAt
		row.DoneBy = doneBy
		row.DoneReason = "closed for test"
		row.StartError = startErr
		row.UpdatedAt = closedAt
		if err := st.CreateTodo(context.Background(), *row); err != nil {
			t.Fatalf("persist closed todo %s: %v", todoID, err)
		}
		if supervisionState != "" {
			if err := st.PutTodoSupervision(context.Background(), db.TodoSupervisionRow{
				TodoID: todoID, Supervisor: row.Origin, State: supervisionState, UpdatedAt: closedAt,
			}); err != nil {
				t.Fatalf("persist supervision %s: %v", todoID, err)
			}
		}
	}
	setupPlannedStoppedTodo := func(t *testing.T, dispatchNotes, readonly bool) (*assistant.Service, *notesStore, *notesTestHub, string) {
		t.Helper()
		svc, st, hub := newNotesService(t, dispatchNotes, false)
		task := map[string]any{
			"title":       "Closed successor notes task",
			"prompt":      "Initial work on widget",
			"goal":        "Inspect widget handlers and verify edge cases",
			"role":        "worker",
			"readonly":    readonly,
			"done_when":   []string{"Targeted tests pass"},
			"machine":     "server",
			"cwd":         "/code/app",
			"project":     "widget",
			"agent_notes": []string{"deploy"},
		}
		raw, _ := json.Marshal(map[string]any{"tasks": []any{task}})
		res := svc.Tool(context.Background(), assistant.ToolCall{Name: "task_plan", MachineID: "server", SessionID: "conv1", Arguments: raw})
		if res.IsError {
			t.Fatalf("task_plan: %s", toolResultText(res))
		}
		if planID := rpPlanIDRe.FindString(toolResultText(res)); planID != "" {
			startTaskPlanHTTP(t, svc, planID)
		}
		hub.waitStarts(t, 1)
		waitLinkedSession(t, svc, &hub.roleBoundaryHub, "notes-sess-1")
		req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
		req.Header.Set(assistantwire.ManagerHeader, "assistant")
		req.Header.Set(assistantwire.RoleHeader, "full")
		w := httptest.NewRecorder()
		svc.ServeHTTP(w, req)
		var list struct {
			Todos []struct {
				ID    string `json:"id"`
				Title string `json:"title"`
			} `json:"todos"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		var todoID string
		for _, td := range list.Todos {
			if td.Title == "Closed successor notes task" {
				todoID = td.ID
				break
			}
		}
		if todoID == "" {
			t.Fatalf("todo for Closed successor notes task not found")
		}
		seedTodoDecision(t, st, todoID, "SETTLED_DECISION_USE_WAL_51977")
		hub.markSessionStopped("notes-sess-1", "completed initial pass")
		return svc, st, hub, todoID
	}

	t.Run("hub_closed_task_successors_receive_agent_notes", func(t *testing.T) {
		for _, tc := range []struct {
			name             string
			readonly         bool
			doneBy           string
			supervisionState string
		}{
			{name: "auto_completed_readonly", readonly: true, doneBy: db.DoneByAuto},
			{name: "review_accepted_writable", readonly: false, doneBy: db.DoneByReview, supervisionState: "accepted"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, st, hub, todoID := setupPlannedStoppedTodo(t, true, tc.readonly)
				closeTodoInStore(t, st, todoID, tc.doneBy, "", tc.supervisionState)
				reloaded := reloadNotesService(st, hub)

				sendTodoMessage(t, reloaded, "conv1", todoID, "Please cover the remaining edge case")
				hub.waitStarts(t, 2)
				succPrompt, _ := hub.startAt(1)["prompt"].(string)
				for _, want := range []string{
					"<persona-agent-notes>",
					"SHARED_WORKING_RULE_51977",
					"WIDGET_PROJECT_RULE_51977",
					"DEPLOY_NAMED_RULE_51977",
					"SETTLED_DECISION_USE_WAL_51977",
					"Please cover the remaining edge case",
				} {
					if !strings.Contains(succPrompt, want) {
						t.Fatalf("%s closed-task successor missing %q:\n%s", tc.name, want, succPrompt)
					}
				}
			})
		}
	})

	t.Run("non_hub_closed_task_successors_skip_agent_notes", func(t *testing.T) {
		for _, tc := range []struct {
			name             string
			doneBy           string
			startErr         string
			supervisionState string
		}{
			{name: "user_closed", doneBy: ""},
			{name: "cancelled", doneBy: db.DoneByCancelled, supervisionState: "cancelled"},
			{name: "legacy_review_cancelled", doneBy: db.DoneByReview, supervisionState: "cancelled"},
			{name: "failed_start", doneBy: db.DoneByAuto, startErr: "launcher refused"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, st, hub, todoID := setupPlannedStoppedTodo(t, true, false)
				closeTodoInStore(t, st, todoID, tc.doneBy, tc.startErr, tc.supervisionState)
				reloaded := reloadNotesService(st, hub)

				sendTodoMessage(t, reloaded, "conv1", todoID, "Follow up on non-reopenable task")
				hub.waitStarts(t, 2)
				succPrompt, _ := hub.startAt(1)["prompt"].(string)
				for _, forbid := range []string{
					"<persona-agent-notes>",
					"SHARED_WORKING_RULE_51977",
					"WIDGET_PROJECT_RULE_51977",
					"DEPLOY_NAMED_RULE_51977",
				} {
					if strings.Contains(succPrompt, forbid) {
						t.Fatalf("%s closed-task successor unexpectedly received %q:\n%s", tc.name, forbid, succPrompt)
					}
				}
			})
		}
	})

	t.Run("hub_closed_task_successor_respects_disabled_dispatch", func(t *testing.T) {
		_, st, hub, todoID := setupPlannedStoppedTodo(t, false, true)
		closeTodoInStore(t, st, todoID, db.DoneByAuto, "", "")
		reloaded := reloadNotesService(st, hub)

		sendTodoMessage(t, reloaded, "conv1", todoID, "Continue without notes")
		hub.waitStarts(t, 2)
		succPrompt, _ := hub.startAt(1)["prompt"].(string)
		if strings.Contains(succPrompt, "<persona-agent-notes>") {
			t.Fatalf("disabled agent_notes_dispatch injected notes on closed-task successor:\n%s", succPrompt)
		}
		if calls := hub.gitCalls(); calls != 0 {
			t.Fatalf("disabled agent_notes_dispatch ran %d git.status probes, want 0", calls)
		}
	})

	t.Run("hub_closed_guest_and_visitor_successors_do_not_leak_agent_notes", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			origin assistant.StartParams
		}{
			{
				name: "guest_session",
				origin: assistant.StartParams{
					NewSessionID: "guest-closed-succ",
					Origin:       conversationhistory.OriginChannel,
					OriginRef:    "larkx",
					GuestTools:   []string{"task_create", "task_plan"},
				},
			},
			{
				name: "visitor_dm",
				origin: assistant.StartParams{
					NewSessionID: "visit-closed-succ",
					Origin:       conversationhistory.OriginChannel,
					OriginRef:    "larkx",
					Visitor:      true,
					DMVisitor:    "visit-closed-succ",
				},
			},
			{
				name: "visitor_flag_only",
				origin: assistant.StartParams{
					NewSessionID: "visit-flag-closed-succ",
					Origin:       conversationhistory.OriginChannel,
					OriginRef:    "larkx",
					Visitor:      true,
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				svc, st, hub := newNotesService(t, true, false)
				startConversation(t, svc, tc.origin)
				raw, _ := json.Marshal(map[string]any{"title": "External closed task"})
				res := svc.Tool(context.Background(), assistant.ToolCall{Name: "task_create", MachineID: "server", SessionID: tc.origin.NewSessionID, Arguments: raw})
				if res.IsError {
					t.Fatalf("task_create: %s", toolResultText(res))
				}
				var out struct {
					Task struct {
						ID string `json:"id"`
					} `json:"task"`
				}
				if err := json.Unmarshal([]byte(toolResultText(res)), &out); err != nil {
					t.Fatal(err)
				}
				seedTodoDecision(t, st, out.Task.ID, "SETTLED_DECISION_USE_WAL_51977")
				hub.roleTestHub.mu.Lock()
				hub.roleTestHub.sessions = append(hub.roleTestHub.sessions, proto.Session{
					SessionID: "stopped-closed-ext", MachineID: "server", Cwd: "/code/app",
					Agent: "claude", Launcher: "claude",
					Status: proto.StatusOffline, LastText: "prior reply", UpdatedAt: time.Now().UTC(),
				})
				hub.roleTestHub.mu.Unlock()
				linkReviewAgent(t, svc, out.Task.ID, "server", "stopped-closed-ext")
				closeTodoInStore(t, st, out.Task.ID, db.DoneByAuto, "", "")
				reloaded := reloadNotesService(st, hub)

				sendTodoMessage(t, reloaded, tc.origin.NewSessionID, out.Task.ID, "Follow up")
				hub.waitStarts(t, 1)
				succPrompt, _ := hub.startAt(0)["prompt"].(string)
				for _, forbid := range []string{"<persona-agent-notes>", "SHARED_WORKING_RULE_51977", "WIDGET_PROJECT_RULE_51977", "SETTLED_DECISION_USE_WAL_51977"} {
					if strings.Contains(succPrompt, forbid) {
						t.Fatalf("%s closed-task successor leaked owner data %q:\n%s", tc.name, forbid, succPrompt)
					}
				}
			})
		}
	})
}
