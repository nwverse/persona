package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// redactionStore is the integration store with the feed of the conversations.
type redactionStore struct {
	*intMemStore
	feedMu sync.Mutex
	feed   []db.FeedRow
}

func newRedactionStore() *redactionStore {
	return &redactionStore{intMemStore: &intMemStore{MemStore: &platformtest.MemStore{}, planUpdated: make(chan db.TaskPlanRow, 64), placementAdded: make(chan struct{}, 1)}}
}

func (st *redactionStore) AppendFeed(_ context.Context, row db.FeedRow) error {
	st.feedMu.Lock()
	defer st.feedMu.Unlock()
	st.feed = append(st.feed, row)
	return nil
}

func (st *redactionStore) Feed(_ context.Context, conversation string, _ time.Time, _ int) ([]db.FeedRow, error) {
	st.feedMu.Lock()
	defer st.feedMu.Unlock()
	return slices.DeleteFunc(slices.Clone(st.feed), func(r db.FeedRow) bool { return r.Conversation != conversation }), nil
}

func (st *redactionStore) FeedByRef(_ context.Context, ref string, _ []string, _ int) ([]db.FeedRow, error) {
	st.feedMu.Lock()
	defer st.feedMu.Unlock()
	return slices.DeleteFunc(slices.Clone(st.feed), func(r db.FeedRow) bool { return r.Ref != ref }), nil
}

func (st *redactionStore) OpenTaskPlans(ctx context.Context) ([]db.TaskPlanRow, error) {
	plans, err := st.TaskPlans(ctx, "main-sess")
	return slices.DeleteFunc(plans, func(p db.TaskPlanRow) bool { return p.State != "open" }), err
}

// storedTodos is that store with to-dos an earlier run wrote. The tests only read them.
type storedTodos struct {
	*redactionStore
	*platformtest.RestartTodos
	unusedTodoWrites
}

func (st storedTodos) GetTodo(ctx context.Context, id string) (*db.TodoRow, error) {
	rows, err := st.ListTodos(ctx)
	for _, row := range rows {
		if row.ID == id {
			return &row, err
		}
	}
	return nil, err
}

// unusedTodoWrites completes the to-do store, without which the manager keeps its to-dos in memory.
type unusedTodoWrites interface {
	UpdateTodo(context.Context, string, *string, *string, *bool, time.Time) (*db.TodoRow, error)
	SeeTodo(context.Context, string, *time.Time) (*db.TodoRow, error)
	AutoSeeTodo(context.Context, string, time.Time, *time.Time, time.Time) (*db.TodoRow, bool, error)
	RestoreTodo(context.Context, string, time.Time) (*db.TodoRow, error)
	SetTodoSomeday(context.Context, string, *time.Time) (*db.TodoRow, error)
	ClaimTodoReminder(context.Context, string, time.Time, time.Time) (bool, error)
	RetitleTodo(context.Context, string, string, string, time.Time) (*db.TodoRow, bool, error)
	AutoDoneTodo(context.Context, string, string, time.Time, time.Time, func() error, ...*db.TodoRun) (*db.TodoRow, bool, error)
	RetryTodo(context.Context, string, time.Time, ...time.Time) (*db.TodoRow, *db.TodoRun, error)
	LinkTodoSpace(context.Context, string, string, string, time.Time, db.KeptLinks) (string, error)
	UnlinkTodoSpace(context.Context, string, string, string, db.KeptLinks) error
	RenameTodoSpace(context.Context, string, string, string, db.KeptLinks) (bool, error)
	LinkTodoAgentOfDoneTask(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error)
	AutoLinkUnlinkedTodoAgent(context.Context, string, string, string, string, string, string, string, string, string, time.Time, *db.TodoRun) (bool, []string, error)
	UnlinkTodoAgent(context.Context, string, string, string) error
	CommitTodoAnswer(context.Context, string, []db.TodoDecisionRow, map[string]any, time.Time) (*db.TodoRow, []db.TodoDecisionRow, error)
	SetTodoDecisionSupersedes(context.Context, string, string, string, time.Time) (*db.TodoDecisionRow, time.Time, error)
	ReportConcern(context.Context, db.TodoDecisionRow, string) (*db.TodoRow, bool, error)
	SetTodoThread(context.Context, string, db.TodoThread, time.Time) error
	ClearTodoThread(context.Context, string, time.Time) (bool, error)
	SetTodoExternalRun(context.Context, string, assistantwire.TodoExternalRun, time.Time) (*db.TodoRow, error)
	CompareAndSetTodoExternalRun(context.Context, string, db.TodoExternalRunReview, time.Time, *db.TodoExternalRunFollowUp) (*db.TodoRow, error)
	ClearTodoExternalRun(context.Context, string, time.Time) (*db.TodoRow, error)
	SetTodoSource(context.Context, string, db.TodoSource) error
	StopTodoSourceReport(context.Context, string, time.Time) (bool, error)
	PlanTodoSourceReport(context.Context, string, string, time.Time, bool, *time.Time) (bool, error)
	ClaimTodoSourceReport(context.Context, string, time.Time, int) (int, string, bool, bool, error)
	ReleaseTodoSourceReport(context.Context, string) error
	ClearTodoSourcePlan(context.Context, string) (bool, error)
}

// redactionHub is a manager whose own computer has the sessions listed and a limit of working sessions, with what it logs.
func redactionHub(t *testing.T, limit int, sessions []proto.Session, st assistant.Store) (*assistant.Service, func() string) {
	t.Helper()
	ctx := t.Context()
	for key, value := range map[string]any{
		"assistant.admission": map[string]any{"enabled": true, "hub_max_claude_procs": limit},
		"assistant":           map[string]any{"machine_id": "hub-box", "main": "main-sess", "orchestration_policy": "autonomous"},
	} {
		if err := st.PutSetting(ctx, key, value); err != nil {
			t.Fatal(err)
		}
	}
	hub := newIntTestHub()
	hub.sessions["hub-box"] = sessions
	var mu sync.Mutex
	var logs strings.Builder
	svc := assistant.New(assistant.Options{ID: "assistant", Hub: hub, Devices: newIntTestDevices(hub),
		Store: func() assistant.Store { return st }, Modules: []modapi.Module{},
		Logf: func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			fmt.Fprintf(&logs, format+"\n", args...)
		}})
	svc.FleetUp(ctx)
	svc.NodeEvent("hub-box", "sessions.changed", nil)
	return svc, func() string {
		mu.Lock()
		defer mu.Unlock()
		return logs.String()
	}
}

func redactionMain(status string) proto.Session {
	return proto.Session{SessionID: "main-sess", Assistant: true, Status: status, Cwd: "/home/dev/.persona/assistant", PermissionMode: "default"}
}

// mainTool is what the main conversation's call of a tool answers.
func mainTool(t *testing.T, svc *assistant.Service, name, args string) string {
	t.Helper()
	r := svc.Tool(t.Context(), assistant.ToolCall{MachineID: "hub-box", SessionID: "main-sess", Name: name, Arguments: json.RawMessage(args)})
	if len(r.Content) == 0 {
		t.Fatalf("%s answered nothing", name)
	}
	return r.Content[0].Text
}

const startOnHub = `{"machine":"hub-box","cwd":"/work/repo","prompt":"Check build","launcher":"fast"}`

// A task pinned to a full computer waits in the gate's queue. Every route that repeats why tells an extension and a scoped
// token the limit alone, and the log names no session by its title.
func TestQueuedRefusalNamesNobodyOnAnyRoute(t *testing.T) {
	const publicTitle, privateTitle = "Public Repo Secret Title", "Private Cardiology Notes"
	st := newRedactionStore()
	svc, logs := redactionHub(t, 1, []proto.Session{
		redactionMain(proto.StatusWorking),
		{SessionID: "pub-1", Status: proto.StatusWorking, Title: publicTitle, Cwd: "/work/repo"},
		{SessionID: "priv-1", Status: proto.StatusWorking, Title: privateTitle, Space: "health", Cwd: identity.HealthDir("/home/dev")},
	}, st)
	mainTool(t, svc, "task_plan", `{"tasks":[{"title":"Plain public task","prompt":"Run checks","cwd":"/home/dev/repo","role":"worker","readonly":true,"goal":"x","user_requested":true,"why":"y","machine":"hub-box"}]}`)

	var planID, todoID string
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	for todoID == "" {
		select {
		case p := <-st.planUpdated:
			var tasks []struct {
				TodoID string `json:"todo_id"`
				Queue  *struct {
					Key    string `json:"key"`
					Reason string `json:"reason"`
				} `json:"queue"`
			}
			if err := json.Unmarshal(p.Tasks, &tasks); err != nil {
				t.Fatal(err)
			}
			if len(tasks) == 1 && tasks[0].Queue != nil && tasks[0].Queue.Key == "assistant-tasks.admission_procs" {
				planID, todoID = p.ID, tasks[0].TodoID
				if !strings.Contains(tasks[0].Queue.Reason, publicTitle) || strings.Contains(string(p.Tasks), privateTitle) || strings.Contains(string(p.Tasks), "priv-1") {
					t.Fatalf("the stored reason names the ordinary session and only counts the private one: %s", p.Tasks)
				}
			}
		case <-deadline.C:
			t.Fatalf("the refused task never entered the queue: %s", logs())
		}
	}

	journey, plan, feed := "/api/v1/todos/"+todoID+"/journey", "/api/v1/task-plans/"+planID, "/api/v1/assistant/conversations/main-sess/feed"
	for _, path := range []string{feed, journey, "/api/v1/todos/" + todoID + "/trace", plan, "/api/v1/todos/" + todoID, "/api/v1/todos", "/api/v1/assistant/placement/pending"} {
		for _, role := range []string{"extension", "scoped", "readonly"} {
			w := placementRoleRequest(svc, http.MethodGet, path, "", role)
			body := w.Body.String()
			for _, word := range []string{publicTitle, "pub-1", privateTitle, "priv-1", "main chat", "includes_main", "private space session", "private_sessions", "3 working sessions"} {
				if strings.Contains(body, word) {
					t.Errorf("%s GET %s tells %q: %s", role, path, word, body)
				}
			}
			if (path == feed || path == journey || path == plan) && (w.Code != http.StatusOK || !strings.Contains(body, "Working sessions are already at their limit of 1.")) {
				t.Errorf("%s GET %s: %d, want the limit that was met: %s", role, path, w.Code, body)
			}
		}
	}
	for _, path := range []string{feed, plan} {
		if body := placementRoleRequest(svc, http.MethodGet, path, "", "full").Body.String(); !strings.Contains(body, publicTitle) {
			t.Errorf("the owner's %s names the ordinary session: %s", path, body)
		}
	}

	// The entry is logged after the row is written, which the log's own line says.
	waitForLog(t, logs, "admission queued (attempt 1)")
	out := logs()
	for _, word := range []string{publicTitle, privateTitle, "priv-1"} {
		if strings.Contains(out, word) {
			t.Errorf("the log tells %q: %s", word, out)
		}
	}
}

func waitForLog(t *testing.T, logs func() string, line string) {
	t.Helper()
	deadline, tick := time.NewTimer(10*time.Second), time.NewTicker(5*time.Millisecond)
	defer deadline.Stop()
	defer tick.Stop()
	for !strings.Contains(logs(), line) {
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatalf("never logged %q: %s", line, logs())
		}
	}
}

// An Agent whose directory its computer does not report is no conversation of a space: the refusal names it exactly when the
// conversation's own list of Agents does.
func TestRefusalNamesAgentWithoutDirectoryAsAgentsListDoes(t *testing.T) {
	const title = "Agent without a directory"
	svc, _ := redactionHub(t, 1, []proto.Session{redactionMain(proto.StatusIdle), {SessionID: "nocwd-1", Status: proto.StatusWorking, Title: title}}, newRedactionStore())
	if list := mainTool(t, svc, "agents_list", `{}`); !strings.Contains(list, title) {
		t.Fatalf("precondition: agents_list names it: %s", list)
	}
	if got := mainTool(t, svc, "agent_start", startOnHub); !strings.Contains(got, "Active: "+title) {
		t.Errorf("the refusal names it too: %s", got)
	}
}

// Rows an earlier release wrote keep its sentence, in the language of then and with the title of a to-do from the health
// conversation in it: a plan that waits, a to-do that failed to start, and the feed's card of the plan.
func TestStoredRefusalNamesNobodyOnAnyRoute(t *testing.T) {
	const secret, ordinary = "Compare cardiology lab results", "Quarterly numbers. Active: draft, v2"
	const waiting, failed = "todo_00000000000000a1", "todo_00000000000000a2"
	now := time.Now().UTC().Truncate(time.Second)
	for _, lang := range i18n.Langs {
		t.Run(string(lang), func(t *testing.T) {
			args := i18n.Args{"count": 2, "limit": 2, admissionline.ProcsArgSource: admissionline.ProcsSourceSessions}
			admissionline.AttachProcsOccupants(args, []admissionline.ProcsOccupant{
				admissionline.NewProcsOccupant("worker-1", secret, false), admissionline.NewProcsOccupant("worker-2", ordinary, false)}, 0)
			reason := admissionline.FormatProcsText(lang, args)
			limit, _ := admissionline.FormatScopedProcsText(lang, i18n.Args{"limit": 2})
			delete(args, admissionline.ProcsArgSource) // as before the counting source was recorded

			tasks := []map[string]any{{"todo_id": waiting, "title": "Renew the passport", "prompt": "x", "machine": "hub-box", "cwd": "/work/repo",
				"why": "needed (" + reason + ")", "reroute": map[string]any{"from_machine": "a", "to_machine": "hub-box", "reason": reason},
				"queue": map[string]any{"key": admissionline.ProcsKey, "reason": reason, "attempt": 1, "queued_at": now, "next_at": now.Add(time.Hour)},
				"placement": map[string]any{"id": "pl_1", "at": now, "mode": "enforce", "requested": "hub-box", "status": "waiting", "reason_key": admissionline.ProcsKey, "reason": reason, "error": reason,
					"candidates": []map[string]any{{"machine": "hub-box", "filters": []map[string]any{{"key": admissionline.ProcsKey, "args": args}}}}},
			}}
			raw, err := json.Marshal(tasks)
			if err != nil {
				t.Fatal(err)
			}
			card, err := json.Marshal(map[string]any{"plan": map[string]any{"id": "plan_old", "conversation": "main-sess", "tasks": tasks, "state": "started", "created_at": now, "updated_at": now}})
			if err != nil {
				t.Fatal(err)
			}
			rows := newRedactionStore()
			if err := rows.CreateTaskPlan(t.Context(), db.TaskPlanRow{ID: "plan_old", Conversation: "main-sess", Tasks: raw, State: "started", CreatedAt: now, UpdatedAt: now}); err != nil {
				t.Fatal(err)
			}
			if err := rows.AppendFeed(t.Context(), db.FeedRow{ID: "f_1", Conversation: "main-sess", At: now, Kind: "plan", Ref: "plan_old", Body: card}); err != nil {
				t.Fatal(err)
			}
			todos := platformtest.NewRestartTodos(&sync.Mutex{}, map[string]db.TodoRow{
				waiting: {ID: waiting, Title: "Renew the passport", Origin: "main-sess", CreatedAt: now, UpdatedAt: now},
				failed:  {ID: failed, Title: "Book the train", Origin: "main-sess", StartError: reason, CreatedAt: now, UpdatedAt: now},
			})
			svc, _ := redactionHub(t, 2, []proto.Session{redactionMain(proto.StatusIdle)}, storedTodos{redactionStore: rows, RestartTodos: todos})

			feed, plan, todo := "/api/v1/assistant/conversations/main-sess/feed", "/api/v1/task-plans/plan_old", "/api/v1/todos/"
			told := map[string]bool{feed: true, plan: true, todo + failed: true, todo + waiting + "/journey": true}
			for _, path := range []string{feed, plan, "/api/v1/task-plans?conversation=main-sess", "/api/v1/todos", todo + waiting, todo + waiting + "/timeline",
				todo + waiting + "/journey", todo + waiting + "/trace", todo + failed, todo + failed + "/timeline", todo + failed + "/journey", todo + failed + "/trace"} {
				if owner := placementRoleRequest(svc, http.MethodGet, path, "", "full"); owner.Code != http.StatusOK || told[path] && !strings.Contains(owner.Body.String(), secret) {
					t.Errorf("full GET %s: %d, want what was stored: %s", path, owner.Code, owner.Body)
				}
				for _, role := range []string{"extension", "scoped", "readonly"} {
					w := placementRoleRequest(svc, http.MethodGet, path, "", role)
					body := w.Body.String()
					for _, word := range []string{secret, "Quarterly", "draft, v2", "worker-1", "worker-2", "session_ids"} {
						if strings.Contains(body, word) {
							t.Errorf("%s GET %s tells %q: %s", role, path, word, body)
						}
					}
					if w.Code != http.StatusOK || told[path] && !strings.Contains(body, limit) {
						t.Errorf("%s GET %s: %d, want the limit alone: %s", role, path, w.Code, body)
					}
				}
			}
		})
	}
}

// A to-do that came from the health conversation is kept in the store and worked on in an ordinary directory. Right after
// a restart nothing read it yet: the first refusal still counts its session, as the main conversation's lists leave it out.
func TestRefusalOnlyCountsStoredHiddenOriginTodo(t *testing.T) {
	const secret, own = "Compare cardiology lab results", "Lab results agent"
	now := time.Now()
	todos := platformtest.NewRestartTodos(&sync.Mutex{}, map[string]db.TodoRow{
		"todo_00000000000000c1": {ID: "todo_00000000000000c1", Title: secret, Origin: "health-sess", CreatedAt: now, UpdatedAt: now}})
	if _, err := todos.LinkTodoAgentWithSource(t.Context(), "todo_00000000000000c1", "hub-box", "worker-1", own, "/work/repo", "claude", "", "", "", now); err != nil {
		t.Fatal(err)
	}
	svc, logs := redactionHub(t, 2, []proto.Session{
		redactionMain(proto.StatusIdle),
		{SessionID: "health-sess", Assistant: true, Status: proto.StatusIdle, Space: "health", Cwd: identity.HealthDir("/home/dev")},
		{SessionID: "worker-1", Status: proto.StatusWorking, Cwd: "/work/repo", Title: own},
		{SessionID: "worker-2", Status: proto.StatusWorking, Cwd: "/work/repo", Title: "Quarterly numbers"},
	}, storedTodos{redactionStore: newRedactionStore(), RestartTodos: todos})
	got := mainTool(t, svc, "agent_start", startOnHub)
	if !strings.Contains(got, "Active: Quarterly numbers, 1 private space session.") {
		t.Errorf("the ordinary session is named and the other counted: %s", got)
	}
	if owner := placementRoleRequest(svc, http.MethodGet, "/api/v1/todos", "", "full").Body.String(); !strings.Contains(owner, secret) {
		t.Fatalf("precondition: the owner's own list has the to-do: %s", owner)
	}
	got += logs()
	for _, word := range []string{secret, own, "worker-1"} {
		if strings.Contains(got, word) {
			t.Errorf("the refusal or its log tells %q: %s", word, got)
		}
	}
}

// An automatic placement that waited too long gives up with the refusal it kept, whose titles stay out of the log.
func TestPlacementGiveUpLogsNobody(t *testing.T) {
	const title = "Quarterly numbers"
	now := time.Now().UTC()
	args := i18n.Args{"count": 1, "limit": 1, admissionline.ProcsArgSource: admissionline.ProcsSourceSessions}
	admissionline.AttachProcsOccupants(args, []admissionline.ProcsOccupant{admissionline.NewProcsOccupant("worker-1", title, false)}, 0)
	reason := admissionline.FormatProcsText("en", args)
	raw, err := json.Marshal([]map[string]any{{"todo_id": "todo_00000000000000d1", "title": "Renew the passport", "prompt": "x", "machine": "auto", "cwd": "/work/repo",
		"queue": map[string]any{"key": "pending_placement", "reason": reason, "attempt": 3, "queued_at": now.Add(-31 * time.Minute), "next_at": now.Add(-time.Minute),
			"placement_wait": map[string]any{"version": 2, "enqueued_at": now.Add(-31 * time.Minute), "fallback_at": now.Add(-time.Minute), "last_reason": reason}}}})
	if err != nil {
		t.Fatal(err)
	}
	st := newRedactionStore()
	if err := st.CreateTaskPlan(t.Context(), db.TaskPlanRow{ID: "plan_wait", Conversation: "main-sess", Tasks: raw, State: "started", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	todos := platformtest.NewRestartTodos(&sync.Mutex{}, map[string]db.TodoRow{
		"todo_00000000000000d1": {ID: "todo_00000000000000d1", Title: "Renew the passport", Origin: "main-sess", CreatedAt: now, UpdatedAt: now}})
	svc, logs := redactionHub(t, 1, []proto.Session{redactionMain(proto.StatusIdle), {SessionID: "worker-1", Status: proto.StatusWorking, Title: title, Cwd: "/work/repo"}},
		storedTodos{redactionStore: st, RestartTodos: todos})
	cancel, done := runPlacementLoop(t, svc)
	defer stopPlacementLoop(cancel, done)
	waitForLog(t, logs, "gave up after")
	if out := logs(); strings.Contains(out, title) || !strings.Contains(out, "Working sessions are already at their limit of 1.") {
		t.Errorf("giving up is logged with the limit alone: %s", out)
	}
}
