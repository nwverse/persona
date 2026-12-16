package devices

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

type fakeTaskStore struct {
	enabled bool
	buckets []db.UsageBucketRow
	agents  []db.TodoAgentRow
	todos   []db.TodoRow
	sup     []db.TodoSupervisionRow
	events  []db.WorkEvent
}

func (f *fakeTaskStore) Setting(_ context.Context, key string, out any) (bool, error) {
	if key != "assistant" {
		return false, nil
	}
	b, _ := json.Marshal(map[string]bool{"usage_task_outcomes": f.enabled})
	return true, json.Unmarshal(b, out)
}

func (f *fakeTaskStore) PutSetting(context.Context, string, any) error { return nil }
func (f *fakeTaskStore) TakeSetting(context.Context, string, any) (bool, error) {
	return false, nil
}

func (f *fakeTaskStore) UsageBucketsRange(_ context.Context, from, to time.Time, _, _, _, _ []string) ([]db.UsageBucketRow, error) {
	var out []db.UsageBucketRow
	for _, b := range f.buckets {
		if !b.Ts.Before(from) && b.Ts.Before(to) {
			out = append(out, b)
		}
	}
	return out, nil
}

func (f *fakeTaskStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	return f.agents, nil
}
func (f *fakeTaskStore) ListTodos(context.Context) ([]db.TodoRow, error) { return f.todos, nil }
func (f *fakeTaskStore) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	return f.sup, nil
}
func (f *fakeTaskStore) WorkEventsBetween(context.Context, time.Time, time.Time, []string) ([]db.WorkEvent, error) {
	return f.events, nil
}

func newTaskTestDevices(st *fakeTaskStore) *Devices {
	return &Devices{opts: Options{Store: st}}
}

func taskBucket(ts time.Time, machine, model string, in int64) db.UsageBucketRow {
	return db.UsageBucketRow{MachineID: machine, Ts: ts, Step: 60, Model: model, Agent: "claude",
		Input: in, CacheRead: 100, Output: 10, Requests: 1}
}

func TestTaskOutcomesSwitchOffReturns404(t *testing.T) {
	d := newTaskTestDevices(&fakeTaskStore{enabled: false})
	mux := http.NewServeMux()
	d.usageTaskOutcomeRoutes(mux)
	req := httptest.NewRequest("GET", "/api/v1/usage/task-outcomes?days=7", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("switch off: status %d, want 404", rec.Code)
	}
}

func TestTaskOutcomesBadDays(t *testing.T) {
	d := newTaskTestDevices(&fakeTaskStore{enabled: true})
	mux := http.NewServeMux()
	d.usageTaskOutcomeRoutes(mux)
	req := httptest.NewRequest("GET", "/api/v1/usage/task-outcomes?days=30", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad days: status %d, want 400", rec.Code)
	}
}

func TestBuildTaskOutcomesReconcilesAndAttributes(t *testing.T) {
	from := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	linked := from.Add(time.Hour)
	released := from.Add(6 * time.Hour)
	st := &fakeTaskStore{
		enabled: true,
		buckets: []db.UsageBucketRow{
			// Inside the unique binding -> attributed to t1.
			taskBucket(from.Add(2*time.Hour), "m1", "seed", 100),
			// Outside every binding -> no_binding.
			taskBucket(from.Add(20*time.Hour), "m1", "seed", 50),
			// Different machine -> no binding.
			taskBucket(from.Add(2*time.Hour), "m2", "seed", 25),
		},
		agents: []db.TodoAgentRow{{TodoID: "t1", MachineID: "m1", SessionID: "s1", LinkedAt: linked, ReleasedAt: &released}},
		todos:  []db.TodoRow{{ID: "t1", Title: "Do the thing", CreatedAt: linked, DoneAt: ptrTime(from.Add(5 * time.Hour))}},
	}
	d := newTaskTestDevices(st)
	ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if !ans.Reconciliation.Reconciled {
		t.Fatalf("reconciliation not closed: %+v", ans.Reconciliation.ByTokenType)
	}
	// in totals: source 175 = attr 100 + unattributed 75.
	for _, p := range ans.Reconciliation.ByTokenType {
		if p.TokenType == "in" {
			if p.SourceTotal != 175 || p.Attributed != 100 || p.Unattributed != 75 || p.Diff != 0 {
				t.Fatalf("in partition %+v", p)
			}
		}
	}
	if len(ans.Tasks) != 1 || ans.Tasks[0].TodoID != "t1" {
		t.Fatalf("tasks = %+v", ans.Tasks)
	}
	if ans.Tasks[0].Tokens.Input != 100 {
		t.Fatalf("task tokens = %+v", ans.Tasks[0].Tokens)
	}
}

func TestBuildTaskOutcomesParentFamilyKeepsDirectOnly(t *testing.T) {
	from := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	parentStart := from.Add(time.Hour)
	parentEnd := from.Add(2*time.Hour + 30*time.Minute)
	childStart := from.Add(2*time.Hour + 30*time.Minute)
	// Sequential (non-overlapping) bindings: aggregated machine/time buckets
	// can only be uniquely attributed when one binding covers the instant.
	st := &fakeTaskStore{
		buckets: []db.UsageBucketRow{
			taskBucket(from.Add(2*time.Hour), "m1", "seed", 100), // parent direct
			taskBucket(from.Add(3*time.Hour), "m1", "sol", 40),   // child
		},
		agents: []db.TodoAgentRow{
			{TodoID: "parent", MachineID: "m1", SessionID: "sp", LinkedAt: parentStart, ReleasedAt: &parentEnd},
			{TodoID: "child", MachineID: "m1", SessionID: "sc", LinkedAt: childStart},
		},
		todos: []db.TodoRow{
			{ID: "parent", Title: "parent", CreatedAt: parentStart, DoneAt: ptrTaskTime(from.Add(5 * time.Hour))},
			{ID: "child", Title: "child", PartOf: "parent", CreatedAt: childStart, DoneAt: ptrTaskTime(from.Add(5 * time.Hour))},
		},
	}
	d := newTaskTestDevices(st)
	ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	var parent *devicewire.UsageTask
	for i := range ans.Tasks {
		if ans.Tasks[i].TodoID == "parent" {
			parent = &ans.Tasks[i]
		}
	}
	if parent == nil {
		t.Fatalf("parent task missing: %+v", ans.Tasks)
	}
	if parent.Tokens.Input != 100 {
		t.Fatalf("parent direct tokens = %d, want 100", parent.Tokens.Input)
	}
	if parent.FamilyTokens.Input != 140 {
		t.Fatalf("parent family tokens = %d, want 140", parent.FamilyTokens.Input)
	}
	if len(parent.ChildTodoIDs) != 1 || parent.ChildTodoIDs[0] != "child" {
		t.Fatalf("child ids = %+v", parent.ChildTodoIDs)
	}
	// Reconciliation still closes: the two records are attributed once each.
	if !ans.Reconciliation.Reconciled {
		t.Fatalf("reconciliation broken: %+v", ans.Reconciliation.ByTokenType)
	}
}

func TestBuildTaskOutcomesCrossModelKeepsSeparateRows(t *testing.T) {
	from := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	linked := from.Add(time.Hour)
	st := &fakeTaskStore{
		buckets: []db.UsageBucketRow{
			taskBucket(from.Add(2*time.Hour), "m1", "seed", 100),
			taskBucket(from.Add(4*time.Hour), "m1", "gpt-6.2-sol-max", 200),
		},
		agents: []db.TodoAgentRow{{TodoID: "t1", MachineID: "m1", SessionID: "s1", LinkedAt: linked}},
		todos:  []db.TodoRow{{ID: "t1", CreatedAt: linked, DoneAt: ptrTaskTime(from.Add(6 * time.Hour))}},
	}
	d := newTaskTestDevices(st)
	ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if len(ans.Tasks) != 1 {
		t.Fatalf("tasks = %d", len(ans.Tasks))
	}
	task := ans.Tasks[0]
	if task.Tokens.Input != 300 {
		t.Fatalf("task total input = %d, want 300", task.Tokens.Input)
	}
	if len(task.Models) != 2 {
		t.Fatalf("model rows = %d (%+v), want 2 separate models", len(task.Models), task.Models)
	}
}

func ptrTaskTime(t time.Time) *time.Time { return &t }

func TestBuildTaskOutcomesMultiBindingUnattributed(t *testing.T) {
	from := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	linked := from.Add(time.Hour)
	st := &fakeTaskStore{
		buckets: []db.UsageBucketRow{taskBucket(from.Add(2*time.Hour), "m1", "seed", 100)},
		agents: []db.TodoAgentRow{
			{TodoID: "t1", MachineID: "m1", SessionID: "s1", LinkedAt: linked},
			{TodoID: "t2", MachineID: "m1", SessionID: "s2", LinkedAt: linked},
		},
		todos: []db.TodoRow{{ID: "t1"}, {ID: "t2"}},
	}
	d := newTaskTestDevices(st)
	ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if len(ans.Tasks) != 0 {
		t.Fatalf("multi-bound bucket must attribute to no task, got %+v", ans.Tasks)
	}
	found := false
	for _, r := range ans.Reconciliation.UnattributedReasons {
		if r.Reason == "multi_binding" && r.Tokens.Input == 100 {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing multi_binding partition: %+v", ans.Reconciliation.UnattributedReasons)
	}
}
