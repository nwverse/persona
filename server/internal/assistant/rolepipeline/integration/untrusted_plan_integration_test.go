package integration_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// readingSource is who asks for read-only work: the conversation, the turn and, where it is for a to-do that was there
// before, where that one came from.
type readingSource struct {
	name, conv string
	todo       *db.TodoRow
	start      *assistant.StartParams
	turn       func(context.Context) context.Context
}

func ownerTurn(ctx context.Context) context.Context { return ctx }

const outsideTurn = "turn reading outside content"

var guestTools = []string{"task_plan", "agent_start", "task_create"}

// untrustedSources are the sources nobody the hub trusts speaks for.
func untrustedSources() []readingSource {
	return []readingSource{
		{name: outsideTurn, conv: "conv1", turn: autonomy.WithExternalDataTurnContext},
		{name: "visitor", conv: "visitor-conv", turn: ownerTurn,
			start: &assistant.StartParams{NewSessionID: "visitor-conv", Origin: conversationhistory.OriginChannel, OriginRef: "channel", GuestTools: guestTools, Visitor: true, DMVisitor: "visitor-conv"}},
		{name: "guest conversation", conv: "guest-conv", turn: ownerTurn,
			start: &assistant.StartParams{NewSessionID: "guest-conv", Origin: conversationhistory.OriginChannel, OriginRef: "channel", GuestTools: guestTools}},
		{name: "to-do of an inbox item", conv: "conv1", todo: &db.TodoRow{Origin: "conv1", InboxItem: "ib_1"}, turn: ownerTurn},
	}
}

func trustedSources() []readingSource {
	return []readingSource{
		{name: "owner", conv: "conv1", turn: ownerTurn},
		{name: "owner's to-do", conv: "conv1", todo: &db.TodoRow{Origin: "conv1"}, turn: ownerTurn},
	}
}

type readingEnv struct {
	*rolePermEnv
	notes *notesTestHub
	todos *notesStore
	from  readingSource
	agent string
}

// setReader has every reading role run on agent.
func setReader(t *testing.T, st *notesStore, agent string) {
	t.Helper()
	roles := map[string]assistantwire.ModelTier{"dev": {Launcher: "claude"}, "look": {Launcher: agent, Readonly: true}, "check": {Launcher: agent, Readonly: true}, "dev-look": {Launcher: "claude", Readonly: true}, "any": {Launcher: agent}, "on-claude": {Launcher: "claude", Readonly: true}, "on-omp": {Launcher: "omp", Readonly: true}}
	if err := st.PutSetting(t.Context(), models.ModelProfilesKey, models.ModelProfiles{Revision: 2, Profiles: []assistantwire.ModelProfile{{ID: "test", Name: "Test", Tiers: roles}}}); err != nil {
		t.Fatal(err)
	}
}

// newReadingEnv is a hub whose reading roles run on agent: claude, which starts in plan, or omp, which takes no mode.
func newReadingEnv(t *testing.T, from readingSource, agent string, before ...db.TodoRow) *readingEnv {
	t.Helper()
	svc, st, hub := newNotesService(t, false, true)
	hub.otherLaunchers = []proto.Launcher{{Name: "omp", Agent: "omp"}, {Name: "pi", Agent: "pi"}}
	setReader(t, st, agent)
	for _, row := range before {
		row.ItemType, row.CreatedAt, row.UpdatedAt = db.ItemTypeTask, time.Now(), time.Now()
		if err := st.CreateTodo(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	if from.todo != nil {
		row, now := *from.todo, time.Now()
		row.ID, row.Title, row.ItemType, row.CreatedAt, row.UpdatedAt = "todo_target", "Look at it", db.ItemTypeTask, now, now
		if err := st.CreateTodo(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	env := &readingEnv{rolePermEnv: &rolePermEnv{svc: svc, hub: &hub.roleBoundaryHub, st: st.roleBoundaryStore}, notes: hub, todos: st, from: from, agent: agent}
	env.setting(t, `{"default_permission_mode":"bypassPermissions","confirm_autonomous":true}`)
	if from.start != nil {
		startConversation(t, svc, *from.start)
	}
	return env
}

func (e *readingEnv) ask(t *testing.T, tool string, args map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return toolResultText(e.svc.Tool(e.from.turn(t.Context()), assistant.ToolCall{Name: tool, MachineID: "server", SessionID: e.from.conv, Arguments: raw}))
}

func (e *readingEnv) plan(t *testing.T, more map[string]any) string {
	t.Helper()
	task := map[string]any{"title": "Look at it", "prompt": "Read the code.", "machine": "server", "cwd": "/code/app", "workspace": "none",
		"why": "here", "goal": "Read it", "done_when": []string{"Summarised"}}
	if e.from.todo != nil {
		task["todo_id"] = "todo_target"
	}
	for k, v := range more {
		task[k] = v
	}
	return e.ask(t, "task_plan", map[string]any{"tasks": []any{task}})
}

// direct starts an Agent without a plan.
func (e *readingEnv) direct(t *testing.T, more map[string]any) string {
	t.Helper()
	args := map[string]any{"machine": "server", "cwd": "/code/app", "prompt": "Read the code."}
	if e.from.todo != nil {
		args["todo_id"] = "todo_target"
	}
	maps.Copy(args, more)
	delete(args, "role") // a plan's
	return e.ask(t, "agent_start", args)
}

// stageAgent is the session of the Agent that runs stage 0, the first Agent started.
func (e *readingEnv) stageAgent(t *testing.T, n int) (id string) {
	t.Helper()
	e.hub.waitStarts(t, n)
	e.until(t, "an Agent runs a stage", func() bool {
		for i := range n {
			if id = fmt.Sprintf("notes-sess-%d", i+1); e.st.recordedStage(t, id) {
				return true
			}
		}
		return false
	})
	waitLinkedSession(t, e.svc, e.hub, id)
	return id
}

// reports has the stage's Agent say it is done, again when the other Agent's start changed the to-do meanwhile.
func (e *readingEnv) reports(t *testing.T, session string, report map[string]any) {
	t.Helper()
	report["kind"] = "done"
	args, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	call, err := json.Marshal(map[string]any{"session_id": session, "name": "report_to_supervisor", "args": json.RawMessage(args), "assistant": false})
	if err != nil {
		t.Fatal(err)
	}
	e.until(t, "the report is taken", func() bool {
		out, handled, err := e.svc.NodeRequest(t.Context(), "server", "mcp.call", call)
		res, ok := out.(proto.ToolResult)
		if err != nil || !handled || !ok || res.IsError && !strings.Contains(toolResultText(res), "the task changed while recording the report") {
			t.Fatalf("report of %s: %v %t %#v", session, err, handled, out)
		}
		return !res.IsError
	})
}

func (e *readingEnv) request(t *testing.T, method, path, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(assistantwire.ManagerHeader, "assistant")
	req.Header.Set(assistantwire.RoleHeader, "full")
	w := httptest.NewRecorder()
	e.svc.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func (e *readingEnv) until(t *testing.T, what string, is func() bool) {
	t.Helper()
	tick, timeout := time.NewTicker(5*time.Millisecond), time.NewTimer(5*time.Second)
	defer tick.Stop()
	defer timeout.Stop()
	for !is() {
		select {
		case <-tick.C:
		case <-timeout.C:
			t.Fatalf("waited for: %s", what)
		}
	}
}

// finishTodo closes the to-do, as a start that failed when startError says so, and restarts the hub.
func (e *readingEnv) finishTodo(t *testing.T, startError string) {
	t.Helper()
	row, err := e.todos.GetTodo(t.Context(), e.todoID(t))
	if err != nil || row == nil {
		t.Fatalf("to-do: %v %v", row, err)
	}
	at := time.Now().UTC().Add(-time.Minute)
	row.DoneAt, row.DoneBy, row.StartError, row.UpdatedAt = &at, db.DoneByAuto, startError, at
	if err := e.todos.CreateTodo(t.Context(), *row); err != nil {
		t.Fatal(err)
	}
	e.restart()
}

// restart starts the hub again, which then knows only what was saved.
func (e *readingEnv) restart() {
	e.svc = assistant.New(assistant.Options{Hub: e.notes, Store: func() assistant.Store { return e.todos }, Logf: func(string, ...any) {},
		KB: &knowledge.Options{Dir: e.notes.kbDir}, Modules: kernel.Builtin(), ID: "assistant"})
}

// todoID is the to-do the plan is for.
func (e *readingEnv) todoID(t *testing.T) string {
	t.Helper()
	if e.from.todo != nil {
		return "todo_target"
	}
	var list struct {
		Todos []struct {
			ID     string `json:"id"`
			PlanID string `json:"plan_id"`
		} `json:"todos"`
	}
	if _, body := e.request(t, http.MethodGet, "/api/v1/todos", ""); json.Unmarshal([]byte(body), &list) != nil {
		t.Fatalf("to-dos: %s", body)
	}
	for _, todo := range list.Todos {
		if todo.PlanID != "" {
			return todo.ID
		}
	}
	t.Fatal("the plan made no to-do")
	return ""
}

// retried retries the to-do's failed start until the computer has received n starts. A retry that comes before the failed
// start let go of the to-do does nothing.
func (e *readingEnv) retried(t *testing.T, n int, with ...string) {
	t.Helper()
	e.until(t, "the failed start is retried", func() bool {
		if e.hub.startCount() >= n {
			return true
		}
		if row, err := e.todos.GetTodo(t.Context(), e.todoID(t)); err == nil && row != nil && row.StartError != "" {
			e.request(t, http.MethodPost, "/api/v1/todos/"+e.todoID(t)+"/retry", cmp.Or(strings.Join(with, ""), `{}`))
		}
		return false
	})
}

func (e *readingEnv) startPlan(t *testing.T, said string) {
	t.Helper()
	id := rpPlanIDRe.FindString(said)
	if id == "" {
		t.Fatalf("no plan to start: %s", said)
	}
	startTaskPlanHTTP(t, e.svc, id)
}

var (
	readTask = map[string]any{"role": "worker", "tier": "look", "readonly": true}
	passed   = map[string]any{"text": "Looked.", "head": strings.Repeat("a", 40), "verdict": "pass", "artifact_ref": "review.md", "findings": []string{}}
)

func stagesTask(stages ...map[string]any) map[string]any {
	return map[string]any{"role": "worker", "role_pipeline": pipelineTask(stages...)["role_pipeline"]}
}

// readings are the ways read-only work starts without asking, then again after the turn that asked for it is over.
// refuse is the start the computer refuses once, from 1 (0: none); again brings on the last start.
var readings = []struct {
	name   string
	task   map[string]any
	refuse int
	again  func(t *testing.T, e *readingEnv, first int)
}{
	{"task retried after a hub restart", readTask, 1, func(t *testing.T, e *readingEnv, _ int) {
		e.until(t, "the failed start is recorded", func() bool {
			row, err := e.todos.GetTodo(t.Context(), e.todoID(t))
			return err == nil && row != nil && row.StartError != ""
		})
		e.restart()
		e.retried(t, 1)
	}},
	{"task continued by another Agent", readTask, 0, func(t *testing.T, e *readingEnv, first int) {
		e.hub.waitStarts(t, first)
		waitLinkedSession(t, e.svc, e.hub, "notes-sess-1")
		e.notes.markSessionStopped("notes-sess-1", "Stopped.")
		e.finishTodo(t, "")
		if code, body := e.request(t, http.MethodPost, "/api/v1/assistant/conversations/"+e.from.conv+"/route", fmt.Sprintf(`{"todo_id":%q,"text":"Go on."}`, e.todoID(t))); code != http.StatusOK {
			t.Fatalf("continue: %d %s", code, body)
		}
	}},
	{"review, then the next stage", stagesTask(review("look"), review("check")), 0, func(t *testing.T, e *readingEnv, first int) {
		e.reports(t, e.stageAgent(t, first), maps.Clone(passed))
	}},
	{"review retried, then the next stage", stagesTask(review("look"), review("check")), 1, func(t *testing.T, e *readingEnv, _ int) {
		retriedStage(t, e, `{}`)
	}},
	{"review retried on a named launcher, then the next stage", stagesTask(review("look"), review("check")), 1, func(t *testing.T, e *readingEnv, _ int) {
		retriedStage(t, e, fmt.Sprintf(`{"launcher":%q}`, e.agent))
	}},
	{"next stage restarted", stagesTask(review("look"), review("check")), 2, func(t *testing.T, e *readingEnv, first int) {
		e.reports(t, e.stageAgent(t, first), maps.Clone(passed))
		e.until(t, "the refused stage can be restarted", func() bool {
			if e.hub.startCount() > first {
				return true
			}
			code, _ := e.request(t, http.MethodPost, "/api/v1/todos/"+e.todoID(t)+"/pipeline/recover", `{"action":"retry_stage","idempotency_key":"again"}`)
			return code == http.StatusOK
		})
	}},
}

// retriedStage retries stage 0, whose first start the computer refused, and has its Agent report.
func retriedStage(t *testing.T, e *readingEnv, with string) {
	t.Helper()
	e.retried(t, 1, with)
	e.until(t, "the retried Agent runs the stage", func() bool { return e.st.recordedStage(t, "notes-sess-2") })
	waitLinkedSession(t, e.svc, e.hub, "notes-sess-2")
	e.reports(t, "notes-sess-2", maps.Clone(passed))
}

// starts runs one reading from start to end and returns what task_plan answered, and the launcher and the mode of every
// start the computer received.
func starts(t *testing.T, from readingSource, agent string, i int) (said string, modes []string) {
	t.Helper()
	e, work, first, want := newReadingEnv(t, from, agent), readings[i], 1, 2
	if work.task["role_pipeline"] == nil && work.refuse > 0 {
		want = 1
	}
	var seen int
	e.hub.mu.Lock()
	e.hub.refuseStart = func(map[string]any) error {
		e.hub.mu.Lock()
		defer e.hub.mu.Unlock()
		if seen++; work.refuse > 0 && seen == work.refuse+first-1 {
			return &rpc.Error{Code: startfailure.DirectoryMissing, Message: "no such directory"}
		}
		return nil
	}
	e.hub.mu.Unlock()
	if said = e.plan(t, work.task); !strings.Contains(said, "without asking") {
		t.Fatalf("it waits: %s", said)
	}
	work.again(t, e, first)
	e.hub.waitStarts(t, want)
	for i := range want {
		start := e.hub.startAt(i)
		mode, _ := start["permission_mode"].(string)
		modes = append(modes, fmt.Sprint(start["launcher"], " ", mode))
	}
	return said, modes
}

// Read-only work starts without asking. For a source nobody the hub trusts speaks for, every Agent of it starts in plan:
// one held back by its instructions alone could write.
func TestUntrustedReadingStartsInPlan(t *testing.T) {
	for _, from := range untrustedSources() {
		for i, work := range readings {
			t.Run(from.name+"/"+work.name, func(t *testing.T) {
				said, modes := starts(t, from, "claude", i)
				if work.task["readonly"] == true && !strings.Contains(said, "permission_mode=plan]") {
					t.Errorf("the caller is told another mode: %s", said)
				}
				if slices.ContainsFunc(modes, func(mode string) bool { return mode != "claude plan" }) {
					t.Errorf("started as %q, want plan", modes)
				}
			})
		}
	}
}

// The owner's own read-only work is as it was: no card asks, and its Agents start in the mode they run in.
func TestTrustedReadingStartsAsBefore(t *testing.T) {
	want := map[string]string{"claude": "claude " + proto.ModeBypass, "omp": "omp "}
	for _, agent := range []string{"claude", "omp"} {
		for _, from := range trustedSources() {
			for i, work := range readings {
				t.Run(agent+"/"+from.name+"/"+work.name, func(t *testing.T) {
					if _, modes := starts(t, from, agent, i); slices.ContainsFunc(modes, func(mode string) bool { return mode != want[agent] }) {
						t.Errorf("started as %q, want %q", modes, want[agent])
					}
				})
			}
		}
	}
}

// An Agent that takes no plan could write, so its read-only work waits for the owner's Start as writing does. It is so
// too when only a later stage runs on one.
func TestUntrustedReadingWithoutPlanAsksTheOwner(t *testing.T) {
	for _, from := range untrustedSources() {
		for name, task := range map[string]map[string]any{"task": readTask, "review": stagesTask(review("look"), review("check")), "later review": stagesTask(review("dev-look"), review("check"))} {
			t.Run(from.name+"/"+name, func(t *testing.T) {
				e := newReadingEnv(t, from, "omp")
				said := e.plan(t, task)
				if n := e.hub.startCount(); n != 0 || !strings.Contains(said, "needs the user's Start") {
					t.Fatalf("%d started: %s", n, said)
				}
				e.startPlan(t, said)
				if from.name == "visitor" && name != "later review" { // for whom no such Agent starts, whoever approves
					e.until(t, "the start is refused", func() bool {
						row, err := e.todos.GetTodo(t.Context(), e.todoID(t))
						return err == nil && row != nil && strings.Contains(row.StartError, "omp picks its own, so nothing was started")
					})
					if n := e.hub.startCount(); n != 0 {
						t.Errorf("%d started for a visitor", n)
					}
					return
				}
				if name == "task" {
					e.hub.waitStarts(t, 1)
					waitLinkedSession(t, e.svc, e.hub, "notes-sess-1")
				} else {
					e.stageAgent(t, 1)
				}
			})
		}
	}
}

// A prerequisite does not stand in for the owner: untrusted reading that waits for one still asks when its Agent takes no
// plan mode, and is released to its queue when it does.
func TestUntrustedGatedReadingWithoutPlanAsksTheOwner(t *testing.T) {
	for _, agent := range []string{"omp", "claude"} {
		t.Run(agent, func(t *testing.T) {
			from := readingSource{name: "to-do of an inbox item", conv: "conv1", turn: ownerTurn,
				todo: &db.TodoRow{Origin: "conv1", InboxItem: "ib_1", PartOf: "todo_root", After: []string{"todo_first"}}}
			e := newReadingEnv(t, from, agent, db.TodoRow{ID: "todo_root", Title: "Request", RequireAcceptedAfter: true},
				db.TodoRow{ID: "todo_first", Title: "First", Origin: "conv1", PartOf: "todo_root"})
			said := e.plan(t, readTask)
			if asks := strings.Contains(said, "needs the user's Start"); asks != (agent == "omp") || e.hub.startCount() != 0 {
				t.Fatalf("asks the owner = %t, %d started: %s", asks, e.hub.startCount(), said)
			}
		})
	}
}

// Work the owner started from its card is approved, whoever asked for it, so its review is not held to plan.
func TestApprovedReviewIsNotHeldToPlan(t *testing.T) {
	for _, from := range untrustedSources() {
		t.Run(from.name, func(t *testing.T) {
			e := newReadingEnv(t, from, "claude")
			e.startPlan(t, e.plan(t, stagesTask(implement, review("look"))))
			e.reports(t, e.stageAgent(t, 1), maps.Clone(implemented))
			e.hub.waitStarts(t, 2)
			if mode := e.hub.startAt(1)["permission_mode"]; mode == proto.ModePlan {
				t.Error("the review started in plan")
			}
		})
	}
}

// agent_start asks nobody about writing, so an untrusted caller's reading starts in plan or not at all. A turn that read
// outside content may not call it at all.
func TestUntrustedDirectReading(t *testing.T) {
	entries := map[string]map[string]any{"read-only": {"capability": "readonly", "tier": "look"}, "review": stagesTask(review("look"))}
	untrusted := untrustedSources()
	for i, from := range append(untrusted, trustedSources()...) {
		for name, entry := range entries {
			for _, agent := range []string{"claude", "omp"} {
				t.Run(from.name+"/"+name+"/"+agent, func(t *testing.T) {
					e := newReadingEnv(t, from, agent)
					said, trusted := e.direct(t, entry), i >= len(untrusted)
					refusal := ""
					if from.name == outsideTurn {
						refusal = "requires owner confirmation before running on untrusted external content"
					} else if agent == "omp" && !trusted {
						refusal = "omp 没有计划模式" // i18n-ignore
					}
					if refusal != "" {
						if n := e.hub.startCount(); n != 0 || !strings.Contains(said, refusal) {
							t.Errorf("%d started: %s", n, said)
						}
						return
					}
					e.hub.waitStarts(t, 1)
					if mode := e.hub.startAt(0)["permission_mode"]; !trusted && mode != proto.ModePlan {
						t.Errorf("started in %v, want plan: %s", mode, said)
					}
				})
			}
		}
	}
}

// The turn that read outside content is over, but what it asked for is not approved: a later turn of the same
// conversation that starts that to-do again does so in plan too, or asks. The owner's own to-do starts as before.
func TestALaterTurnKeepsUntrustedReadingInPlan(t *testing.T) {
	again := []struct {
		name    string
		args    map[string]any
		start   func(*readingEnv, *testing.T, map[string]any) string
		refusal string
		trusted string // the mode of the owner's start on claude
		writes  bool   // no reading asked for
	}{
		{"task_plan", readTask, (*readingEnv).plan, "needs the user's Start", proto.ModeBypass, false},
		{"agent_start", map[string]any{"capability": "readonly", "tier": "look"}, (*readingEnv).direct, "omp 没有计划模式", proto.ModePlan, false}, // i18n-ignore
		{"agent_start review", stagesTask(review("look")), (*readingEnv).direct, "omp 没有计划模式", proto.ModeBypass, false},                      // i18n-ignore
		{"agent_start without a word about reading", nil, (*readingEnv).direct, "stays in plan mode until the user taps Start", proto.ModeBypass, true},
		{"agent_start that may write", map[string]any{"capability": "full", "tier": "any"}, (*readingEnv).direct, "stays in plan mode until the user taps Start", proto.ModeBypass, true},
	}
	for _, from := range []readingSource{untrustedSources()[0], trustedSources()[0]} {
		for _, next := range again {
			for _, agent := range []string{"claude", "omp"} {
				t.Run(from.name+"/"+next.name+"/"+agent, func(t *testing.T) {
					e, outside := newReadingEnv(t, from, "claude"), from.name == outsideTurn
					e.plan(t, readTask)
					e.hub.waitStarts(t, 1)
					waitLinkedSession(t, e.svc, e.hub, "notes-sess-1")
					e.notes.markSessionStopped("notes-sess-1", "Stopped.")
					e.finishTodo(t, "the Agent did not start")
					setReader(t, e.todos, agent)
					e.from.turn = ownerTurn
					args := map[string]any{"todo_id": e.todoID(t)}
					maps.Copy(args, next.args)
					said := next.start(e, t, args)
					if outside && (agent == "omp" || next.writes) {
						if n := e.hub.startCount(); n != 1 || !strings.Contains(said, next.refusal) {
							t.Errorf("%d started: %s", n, said)
						}
						return
					}
					e.hub.waitStarts(t, 2)
					waitLinkedSession(t, e.svc, e.hub, "notes-sess-2")
					want := next.trusted
					if outside {
						want = proto.ModePlan
					}
					if mode := e.hub.startAt(1)["permission_mode"]; agent == "claude" && mode != want {
						t.Errorf("started in %v, want %s: %s", mode, want, said)
					}
				})
			}
		}
	}
}

// A to-do that two started plans name has no one plan to ask, so it counts as held to plan.
func TestReadingThatTwoPlansNameStaysInPlan(t *testing.T) {
	for _, from := range []readingSource{untrustedSources()[0], trustedSources()[0]} {
		for _, agent := range []string{"claude", "omp"} {
			t.Run(from.name+"/"+agent, func(t *testing.T) {
				e := newReadingEnv(t, from, "claude")
				e.plan(t, readTask)
				e.hub.waitStarts(t, 1)
				waitLinkedSession(t, e.svc, e.hub, "notes-sess-1")
				e.notes.markSessionStopped("notes-sess-1", "Stopped.")
				id := e.todoID(t)
				row, err := e.todos.GetTodo(t.Context(), id)
				if err != nil || row == nil {
					t.Fatalf("to-do: %v %v", row, err)
				}
				first, err := e.st.TaskPlan(t.Context(), row.PlanID)
				if err != nil || first == nil {
					t.Fatalf("plan: %v %v", first, err)
				}
				second := *first
				second.ID = "plan_second"
				if err := e.st.CreateTaskPlan(t.Context(), second); err != nil {
					t.Fatal(err)
				}
				row.PlanID = ""
				if err := e.todos.CreateTodo(t.Context(), *row); err != nil {
					t.Fatal(err)
				}
				e.finishTodo(t, "the Agent did not start")
				setReader(t, e.todos, agent)
				e.from.turn = ownerTurn
				again := maps.Clone(readTask)
				again["todo_id"] = id
				said := e.plan(t, again)
				if agent == "omp" {
					if n := e.hub.startCount(); n != 1 || !strings.Contains(said, "needs the user's Start") {
						t.Errorf("%d started: %s", n, said)
					}
					return
				}
				e.hub.waitStarts(t, 2)
				if mode := e.hub.startAt(1)["permission_mode"]; mode != proto.ModePlan {
					t.Errorf("started in %v, want plan: %s", mode, said)
				}
			})
		}
	}
}

// The inbox's own conversation starts nothing itself, and nobody takes over a to-do it made without being handed it.
func TestTheInboxStartsNoReading(t *testing.T) {
	for _, from := range []readingSource{
		{name: "conversation", conv: "inbox-conv", turn: ownerTurn, start: &assistant.StartParams{NewSessionID: "inbox-conv", Origin: conversationhistory.OriginInbox, OriginRef: "ib_1"}},
		{name: "to-do", conv: "conv1", turn: ownerTurn, todo: &db.TodoRow{Origin: conversationhistory.OriginInbox}},
	} {
		t.Run(from.name, func(t *testing.T) {
			e := newReadingEnv(t, from, "claude")
			for _, said := range []string{e.plan(t, readTask), e.plan(t, stagesTask(review("look"))), e.direct(t, map[string]any{"capability": "readonly", "tier": "look"})} {
				if n := e.hub.startCount(); n != 0 || rpPlanIDRe.MatchString(said) {
					t.Errorf("%d started: %s", n, said)
				}
			}
		})
	}
}

// A review beside the Agent that wrote the work starts without asking too, on a to-do that goes on.
func TestUntrustedReviewBesideTheAuthorStartsInPlan(t *testing.T) {
	old := &db.TodoRow{Origin: "conv1", InboxItem: "ib_1"}
	for _, from := range []readingSource{
		{name: "to-do of an inbox item", conv: "conv1", todo: old, turn: ownerTurn},
		{name: outsideTurn, conv: "conv1", todo: &db.TodoRow{Origin: "conv1"}, turn: autonomy.WithExternalDataTurnContext},
	} {
		for _, agent := range []string{"claude", "omp"} {
			t.Run(from.name+"/"+agent, func(t *testing.T) {
				e := newReadingEnv(t, from, agent)
				e.startPlan(t, e.plan(t, map[string]any{"role": "worker", "tier": "dev"}))
				e.hub.waitStarts(t, 1)
				waitLinkedSession(t, e.svc, e.hub, "notes-sess-1")
				var said string
				e.until(t, "the author's start let go of the to-do", func() bool {
					said = e.plan(t, map[string]any{"role": "worker", "tier": "look", "task_type": "review", "title": "Review it"})
					return !strings.Contains(said, "another plan is starting an agent on it")
				})
				if agent == "omp" {
					if n := e.hub.startCount(); n != 1 {
						t.Errorf("%d started: %s", n-1, said)
					}
					return
				}
				if !strings.Contains(said, "without asking") {
					t.Fatalf("no review started: %s", said)
				}
				e.hub.waitStarts(t, 2)
				if mode := e.hub.startAt(1)["permission_mode"]; mode != proto.ModePlan {
					t.Errorf("started in %v, want plan", mode)
				}
			})
		}
	}
}

// Reviews on a to-do that was there before start only the reviewer, never the plan's own Agent, so an unused launcher on
// the plan task does not ask the owner or start beside the review.
func TestUntrustedReviewIgnoresThePlansOwnLauncher(t *testing.T) {
	for _, from := range []readingSource{
		{name: "to-do of an inbox item", conv: "conv1", todo: &db.TodoRow{Origin: "conv1", InboxItem: "ib_1"}, turn: ownerTurn},
		{name: outsideTurn, conv: "conv1", todo: &db.TodoRow{Origin: "conv1"}, turn: autonomy.WithExternalDataTurnContext},
		{name: "owner's to-do", conv: "conv1", todo: &db.TodoRow{Origin: "conv1"}, turn: ownerTurn},
	} {
		for _, own := range []string{"claude", "omp"} {
			t.Run(from.name+"/"+own, func(t *testing.T) {
				e := newReadingEnv(t, from, "claude")
				task := stagesTask(review("look"), review("check"))
				task["launcher"] = own
				said := e.plan(t, task)
				if !strings.Contains(said, "without asking") {
					t.Fatalf("it waits: %s", said)
				}
				e.stageAgent(t, 1)
				if n := e.hub.startCount(); n != 1 {
					t.Fatalf("%d started, want 1", n)
				}
				start := e.hub.startAt(0)
				if start["launcher"] != "claude" {
					t.Fatalf("started %v, want claude", start["launcher"])
				}
				if want := map[bool]string{true: proto.ModeBypass, false: proto.ModePlan}[from.name == "owner's to-do"]; start["permission_mode"] != want {
					t.Fatalf("started in %v, want %s", start["permission_mode"], want)
				}
			})
		}
	}
}

// ownerOpens has the owner's message open the turn, so the hub may release work by itself that is not marked readonly.
func (e *readingEnv) ownerOpens() {
	e.notes.turn = []proto.Item{{ID: "u1", Kind: proto.KindText, Role: "user", Text: "Read the code."}, {ID: "c1", Kind: proto.KindToolUse, Role: "assistant", ToolUseID: "c1"}}
}

// Read-only is asked for in three ways, and the rule is the same for each: for an untrusted source, in plan or on a card.
// pi takes no plan and drops a mode that a task names for it.
func TestEverySpellingOfReadOnlyAsksWithoutPlan(t *testing.T) {
	for spelling, asked := range map[string]map[string]any{"readonly": {"readonly": true}, "capability": {"capability": "readonly"}, "permission": {"permission": "plan"}} {
		task := maps.Clone(asked)
		task["role"], task["tier"] = "worker", "any"
		untrusted := untrustedSources()
		for i, from := range append(untrusted, trustedSources()...) {
			t.Run(spelling+"/"+from.name, func(t *testing.T) {
				e := newReadingEnv(t, from, "pi")
				e.ownerOpens()
				said, asks := e.plan(t, task), i < len(untrusted)
				if strings.Contains(said, "needs the user's Start") != asks {
					t.Errorf("a card asks: %t, want %t: %s", !asks, asks, said)
				}
				if asks {
					if n := e.hub.startCount(); n != 0 {
						t.Errorf("%d started before the owner answered", n)
					}
					return
				}
				e.hub.waitStarts(t, 1)
				waitLinkedSession(t, e.svc, e.hub, "notes-sess-1")
			})
			if from.conv != "conv1" || i >= len(untrusted) {
				continue // a guest's work that is not marked readonly waits for the owner anyway
			}
			t.Run(spelling+"/"+from.name+"/claude", func(t *testing.T) {
				e := newReadingEnv(t, from, "claude")
				e.ownerOpens()
				said := e.plan(t, task)
				e.hub.waitStarts(t, 1)
				if mode := e.hub.startAt(0)["permission_mode"]; mode != proto.ModePlan {
					t.Errorf("started in %v, want plan: %s", mode, said)
				}
				waitLinkedSession(t, e.svc, e.hub, "notes-sess-1")
			})
		}
	}
}

// later are the starts that follow on a to-do whose Agent ran in plan, each with the launcher and the mode of its last
// start. want is what the hub did before it told untrusted sources apart.
var later = []struct {
	name, want string
	next       func(t *testing.T, e *readingEnv)
}{
	{"retried on claude", "claude bypassPermissions", func(t *testing.T, e *readingEnv) { e.failAndRetryOn(t, "claude") }},
	{"retried on omp", "omp ", func(t *testing.T, e *readingEnv) { e.failAndRetryOn(t, "omp") }},
	{"continued", "codex ", func(t *testing.T, e *readingEnv) { e.continued(t, "notes-sess-1") }},
	{"retried on claude, then continued", "claude bypassPermissions", func(t *testing.T, e *readingEnv) { e.retriedThenContinued(t, "claude") }},
	{"retried on omp, then continued", "omp ", func(t *testing.T, e *readingEnv) { e.retriedThenContinued(t, "omp") }},
	{"reviewed on claude", "claude bypassPermissions", func(t *testing.T, e *readingEnv) { e.reviewOn(t, "claude") }},
	{"reviewed on omp", "omp ", func(t *testing.T, e *readingEnv) { e.reviewOn(t, "omp") }},
}

func (e *readingEnv) ok(t *testing.T, path, body string) {
	t.Helper()
	if code, said := e.request(t, http.MethodPost, path, body); code != http.StatusOK {
		t.Fatalf("POST %s: %d %s", path, code, said)
	}
}

func (e *readingEnv) failAndRetryOn(t *testing.T, launcher string) {
	t.Helper()
	e.notes.markSessionStopped("notes-sess-1", "Stopped.")
	e.finishTodo(t, "no such directory")
	e.ok(t, "/api/v1/todos/"+e.todoID(t)+"/retry", fmt.Sprintf(`{"launcher":%q}`, launcher))
}

func (e *readingEnv) retriedThenContinued(t *testing.T, launcher string) {
	t.Helper()
	e.failAndRetryOn(t, launcher)
	e.hub.waitStarts(t, 2)
	waitLinkedSession(t, e.svc, e.hub, "notes-sess-2")
	e.keepsMode(t)
	e.continued(t, "notes-sess-2")
}

func (e *readingEnv) continued(t *testing.T, session string) {
	t.Helper()
	e.notes.markSessionStopped(session, "Stopped.")
	e.finishTodo(t, "")
	e.ok(t, "/api/v1/assistant/conversations/"+e.from.conv+"/route", fmt.Sprintf(`{"todo_id":%q,"text":"Go on."}`, e.todoID(t)))
}

func (e *readingEnv) reviewOn(t *testing.T, launcher string) {
	t.Helper()
	e.notes.markSessionStopped("notes-sess-1", "Stopped.")
	e.ok(t, "/api/v1/todos/"+e.todoID(t)+"/pipeline", fmt.Sprintf(`{"stages":[{"role":"@on-%s","kind":"review","prompt":"Review it."}]}`, launcher))
}

// keepsMode has the plan keep the mode its Agent started in, as it does when the start also changed the computer or the
// reason on its card.
func (e *readingEnv) keepsMode(t *testing.T) {
	t.Helper()
	plans, err := e.todos.TaskPlans(t.Context(), "")
	if err != nil || len(plans) != 1 {
		t.Fatalf("plans: %v %v", plans, err)
	}
	var tasks []map[string]any
	if err := json.Unmarshal(plans[0].Tasks, &tasks); err != nil {
		t.Fatal(err)
	}
	tasks[0]["start_permission"] = e.hub.startAt(0)["permission_mode"]
	raw, err := json.Marshal(tasks)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := e.todos.UpdateTaskPlan(t.Context(), plans[0].ID, plans[0].State, plans[0].State, raw, time.Now()); err != nil || !ok {
		t.Fatalf("save the plan: %t %v", ok, err)
	}
	e.restart()
}

// The owner's own work may run in plan because they asked for it, and the plan can keep that mode. It says nothing about
// its source, so what follows on the to-do is neither held to plan nor refused.
func TestTheOwnersPlannedWorkIsNotUntrusted(t *testing.T) {
	for _, work := range later {
		t.Run(work.name, func(t *testing.T) {
			e := newReadingEnv(t, trustedSources()[1], "codex")
			if said := e.plan(t, map[string]any{"role": "worker", "tier": "look", "readonly": true, "permission": "plan"}); !strings.Contains(said, "without asking") {
				t.Fatalf("the owner is asked: %s", said)
			}
			e.hub.waitStarts(t, 1)
			waitLinkedSession(t, e.svc, e.hub, "notes-sess-1")
			if mode := e.hub.startAt(0)["permission_mode"]; mode != proto.ModePlan {
				t.Fatalf("the owner's Agent started in %v, want the plan they asked for", mode)
			}
			e.keepsMode(t)
			work.next(t, e)
			n := 2
			if strings.Contains(work.name, "then") {
				n = 3
			}
			e.hub.waitStarts(t, n)
			start := e.hub.startAt(n - 1)
			mode, _ := start["permission_mode"].(string)
			if got := fmt.Sprint(start["launcher"], " ", mode); got != work.want {
				t.Errorf("started as %q, want %q", got, work.want)
			}
		})
	}
}

// Only the hub says that work may only plan.
func TestACallerCannotSayPlanOnly(t *testing.T) {
	e := newReadingEnv(t, trustedSources()[0], "claude")
	said := e.plan(t, map[string]any{"role": "worker", "tier": "look", "readonly": true, "plan_only": true})
	e.hub.waitStarts(t, 1)
	if mode := e.hub.startAt(0)["permission_mode"]; mode != proto.ModeBypass {
		t.Errorf("started in %v: %s", mode, said)
	}
	waitLinkedSession(t, e.svc, e.hub, "notes-sess-1")
}

// place puts the work that waits for a computer on the one there is. The queue's own try may change its version meanwhile.
func (e *readingEnv) place(t *testing.T) {
	t.Helper()
	e.until(t, "the work is placed", func() bool {
		var pending struct {
			Tasks []struct {
				TodoID  string `json:"todo_id"`
				Version int    `json:"version"`
			} `json:"tasks"`
		}
		if _, body := e.request(t, http.MethodGet, "/api/v1/assistant/placement/pending", ""); json.Unmarshal([]byte(body), &pending) != nil || len(pending.Tasks) != 1 {
			return false
		}
		code, _ := e.request(t, http.MethodPost, "/api/v1/assistant/placement/"+pending.Tasks[0].TodoID+"/assign", fmt.Sprintf(`{"machine":"server","reason":"the only one","version":%d}`, pending.Tasks[0].Version))
		return code == http.StatusOK
	})
}

// Work that names no computer, or may move to another, is placed after the plan is made. The owner is asked before that:
// wherever it lands, its Agent takes no plan.
func TestPlacedReadingWithoutPlanAsksTheOwner(t *testing.T) {
	for place, where := range map[string]map[string]any{"no computer": {"machine": ""}, "may move": {"machine": "server", "machine_policy": "flexible"}} {
		untrusted := untrustedSources()
		for i, from := range append(untrusted, trustedSources()...) {
			for _, work := range []struct {
				name string
				task map[string]any
			}{{"task", readTask}, {"review", stagesTask(review("dev-look"), review("check"))}} {
				for _, agent := range []string{"omp", "claude"} {
					t.Run(place+"/"+from.name+"/"+work.name+"/"+agent, func(t *testing.T) {
						e, task := newReadingEnv(t, from, agent), maps.Clone(where)
						maps.Copy(task, work.task)
						said, asks := e.plan(t, task), agent == "omp" && i < len(untrusted)
						if strings.Contains(said, "needs the user's Start") != asks {
							t.Fatalf("a card asks: %t, want %t: %s", !asks, asks, said)
						}
						if asks {
							if n := e.hub.startCount(); n != 0 {
								t.Errorf("%d started before the owner answered", n)
							}
							return
						}
						if task["machine"] == "" {
							if agent == "omp" {
								return // the placement API takes no read-only work for it
							}
							e.place(t)
						}
						if e.hub.waitStarts(t, 1); work.name == "review" {
							e.stageAgent(t, 1)
						} else {
							waitLinkedSession(t, e.svc, e.hub, "notes-sess-1")
						}
						if mode := e.hub.startAt(0)["permission_mode"]; i < len(untrusted) && mode != proto.ModePlan {
							t.Errorf("started in %v, want plan", mode)
						}
					})
				}
			}
		}
	}
}

// With no computer to ask, nobody knows whether the Agent will take plan, so the owner is asked.
func TestReadingWithNoComputerInReachAsksTheOwner(t *testing.T) {
	e := newReadingEnv(t, untrustedSources()[0], "claude")
	e.notes.offline = true
	said := e.plan(t, map[string]any{"role": "worker", "tier": "look", "readonly": true, "machine": ""})
	if n := e.hub.startCount(); n != 0 || !strings.Contains(said, "needs the user's Start") {
		t.Errorf("%d started: %s", n, said)
	}
}
