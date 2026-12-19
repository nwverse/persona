package devices

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

type fakeTaskStore struct {
	enabled         bool
	buckets         []db.UsageBucketRow
	shards          []db.UsageSessionShardRow
	agents          []db.TodoAgentRow
	todos           []db.TodoRow
	sup             []db.TodoSupervisionRow
	events          []db.WorkEvent
	firstDispatches map[string]time.Time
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

func (f *fakeTaskStore) UsageSessionShardsRange(_ context.Context, from, to time.Time, _ []string) ([]db.UsageSessionShardRow, error) {
	var out []db.UsageSessionShardRow
	for _, s := range f.shards {
		if !s.Ts.Before(from) && s.Ts.Before(to) {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeTaskStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	return f.agents, nil
}
func (f *fakeTaskStore) ListTodos(context.Context) ([]db.TodoRow, error) { return f.todos, nil }
func (f *fakeTaskStore) TodoSupervisionReviewsByIDs(_ context.Context, ids []string) ([]db.TodoSupervisionRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	var out []db.TodoSupervisionRow
	for _, s := range f.sup {
		if want[s.TodoID] {
			out = append(out, s)
		}
	}
	return out, nil
}
func (f *fakeTaskStore) WorkEventsBetween(context.Context, time.Time, time.Time, []string) ([]db.WorkEvent, error) {
	return f.events, nil
}

func (f *fakeTaskStore) FirstActiveDispatches(_ context.Context, ids []string) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	for _, id := range ids {
		if t, ok := f.firstDispatches[id]; ok {
			out[id] = t
		}
	}
	return out, nil
}

func newTaskTestDevices(st *fakeTaskStore) *Devices {
	return &Devices{opts: Options{Store: st}}
}

func taskBucket(ts time.Time, machine, model string, in int64) db.UsageBucketRow {
	return db.UsageBucketRow{MachineID: machine, Ts: ts, Step: 60, Model: model, Agent: "claude",
		Input: in, CacheRead: 100, Output: 10, Requests: 1}
}

func TestTaskOutcomesSwitchOffReturns404(t *testing.T) {
	for _, path := range []string{
		"/api/v1/usage/task-outcomes?days=7",
		"/api/v1/usage/task-outcomes/detail?todo_id=t1",
		"/api/v1/usage/coverage-gaps?days=7",
	} {
		d := newTaskTestDevices(&fakeTaskStore{enabled: false})
		mux := http.NewServeMux()
		d.usageTaskOutcomeRoutes(mux)
		req := httptest.NewRequest("GET", path, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s switch off: status %d, want 404", path, rec.Code)
		}
	}
}

// TestTaskOutcomesCancelledContextReturns404 pins the batch-10 gate: a context
// already cancelled before the gate runs is treated as off on all three routes.
func TestTaskOutcomesCancelledContextReturns404(t *testing.T) {
	st := &fakeTaskStore{enabled: true}
	d := newTaskTestDevices(st)
	mux := http.NewServeMux()
	d.usageTaskOutcomeRoutes(mux)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, path := range []string{
		"/api/v1/usage/task-outcomes?days=7",
		"/api/v1/usage/task-outcomes/detail?todo_id=t1",
		"/api/v1/usage/coverage-gaps?days=7",
	} {
		req := httptest.NewRequest("GET", path, nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s cancelled ctx: status %d, want 404", path, rec.Code)
		}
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

func TestBuildTaskOutcomesReconcilesButAggregatedBucketsStayUnattributed(t *testing.T) {
	from := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	linked := from.Add(time.Hour)
	released := from.Add(6 * time.Hour)
	st := &fakeTaskStore{
		enabled: true,
		buckets: []db.UsageBucketRow{
			// Inside the unique binding but the row has no session identity:
			// missing_evidence, never deterministic attribution.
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
	// in totals: source 175 = attributed 0 + unattributed 175 (all buckets lack
	// session/request identity).
	for _, p := range ans.Reconciliation.ByTokenType {
		if p.TokenType == "in" {
			if p.SourceTotal != 175 || p.Attributed != 0 || p.Unattributed != 175 || p.Diff != 0 {
				t.Fatalf("in partition %+v", p)
			}
		}
	}
	if len(ans.Tasks) != 0 {
		t.Fatalf("aggregated buckets must not produce deterministic tasks: %+v", ans.Tasks)
	}
	var me devicewire.UsageReasonPartition
	for _, r := range ans.Reconciliation.UnattributedReasons {
		if r.Reason == "missing_evidence" {
			me = r
		}
	}
	if me.Tokens.Input != 100 {
		t.Fatalf("unique-candidate bucket must be missing_evidence(100), got %+v", me)
	}
}

// ptrTaskTime is a small time pointer helper for fixtures.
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

// TestSessionShardsAttributeDeterministically pins batch 11: a conserved
// session shard with a whole-minute unique binding is attributed to the task,
// while concurrent sessions sharing the machine/time stay separate.
func TestSessionShardsAttributeDeterministically(t *testing.T) {
	minute := time.Date(2026, 12, 16, 2, 0, 0, 0, time.UTC)
	from := minute.Add(-time.Hour)
	to := minute.Add(time.Hour)
	linked := minute.Add(-30 * time.Minute)
	released := minute.Add(30 * time.Minute)
	parent := db.UsageBucketRow{MachineID: "m1", Ts: minute, Step: 60, Model: "seed", Agent: "claude",
		Input: 300, CacheRead: 1000, Output: 30, Requests: 3}
	st := &fakeTaskStore{
		enabled: true,
		buckets: []db.UsageBucketRow{parent},
		shards: []db.UsageSessionShardRow{
			{MachineID: "m1", Ts: minute, Model: "seed", Agent: "claude", SessionID: "s-task",
				Input: 100, CacheRead: 400, Output: 10, Requests: 1},
			// A concurrent session on the same machine/minute: not bound to t1.
			{MachineID: "m1", Ts: minute, Model: "seed", Agent: "claude", SessionID: "s-other",
				Input: 200, CacheRead: 600, Output: 20, Requests: 2},
		},
		agents: []db.TodoAgentRow{{TodoID: "t1", MachineID: "m1", SessionID: "s-task", LinkedAt: linked, ReleasedAt: &released}},
		todos:  []db.TodoRow{{ID: "t1", Title: "task", CreatedAt: linked, DoneAt: ptrTaskTime(released), DoneBy: db.DoneByReview}},
	}
	d := newTaskTestDevices(st)
	ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if !ans.Reconciliation.Reconciled {
		t.Fatalf("reconciliation broken: %+v", ans.Reconciliation.ByTokenType)
	}
	if len(ans.Tasks) != 1 || ans.Tasks[0].TodoID != "t1" {
		t.Fatalf("want exactly t1, got %+v", ans.Tasks)
	}
	if ans.Tasks[0].Tokens.Input != 100 || ans.Tasks[0].Tokens.CacheRead != 400 {
		t.Fatalf("task must get only its shard: %+v", ans.Tasks[0].Tokens)
	}
	// The concurrent session shard is unattributed and the parent total still
	// closes: 300 in = 100 attributed + 200 unattributed.
	for _, p := range ans.Reconciliation.ByTokenType {
		if p.TokenType == "in" && (p.SourceTotal != 300 || p.Attributed != 100 || p.Unattributed != 200 || p.Diff != 0) {
			t.Fatalf("in partition %+v", p)
		}
	}
}

// TestSessionShardMinuteNotFullyCoveredStaysUnattributed: a binding that starts
// inside the minute does not claim the whole shard.
func TestSessionShardPartialMinuteBindingNotAttributed(t *testing.T) {
	minute := time.Date(2026, 12, 16, 2, 0, 0, 0, time.UTC)
	from := minute.Add(-time.Hour)
	to := minute.Add(time.Hour)
	parent := db.UsageBucketRow{MachineID: "m1", Ts: minute, Step: 60, Model: "seed",
		Input: 100, Output: 10, Requests: 1}
	st := &fakeTaskStore{
		buckets: []db.UsageBucketRow{parent},
		shards: []db.UsageSessionShardRow{
			{MachineID: "m1", Ts: minute, Model: "seed", SessionID: "s1", Input: 100, Output: 10, Requests: 1},
		},
		// Link starts 20s into the minute: does not cover [minute,minute+60s).
		agents: []db.TodoAgentRow{{TodoID: "t1", MachineID: "m1", SessionID: "s1", LinkedAt: minute.Add(20 * time.Second)}},
	}
	d := newTaskTestDevices(st)
	ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if len(ans.Tasks) != 0 {
		t.Fatalf("partial-minute binding must not attribute, got %+v", ans.Tasks)
	}
}

// TestReportedModelIsNotServedEvidence pins the reviewer finding: a minute
// bucket/shard's Agent-reported model is not same-request served evidence. It
// must surface as reported_model while served_model/served_effort stay null and
// evidence is none, even when the model name is non-empty.
func TestReportedModelIsNotServedEvidence(t *testing.T) {
	minute := time.Date(2026, 12, 16, 2, 0, 0, 0, time.UTC)
	from := minute.Add(-time.Hour)
	to := minute.Add(time.Hour)
	link := minute.Add(-30 * time.Minute)
	release := minute.Add(30 * time.Minute)
	parent := db.UsageBucketRow{MachineID: "m1", Ts: minute, Step: 60, Model: "gateway/rewritten-model", Agent: "claude",
		Input: 100, Output: 10, Requests: 1}
	st := &fakeTaskStore{
		enabled: true,
		buckets: []db.UsageBucketRow{parent},
		shards: []db.UsageSessionShardRow{
			{MachineID: "m1", Ts: minute, Model: "gateway/rewritten-model", Agent: "claude", SessionID: "s1",
				Input: 100, Output: 10, Requests: 1},
		},
		agents: []db.TodoAgentRow{{TodoID: "t1", MachineID: "m1", SessionID: "s1", LinkedAt: link, ReleasedAt: &release}},
		todos:  []db.TodoRow{{ID: "t1", CreatedAt: link, DoneAt: &release, DoneBy: db.DoneByReview}},
	}
	d := newTaskTestDevices(st)
	ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if len(ans.Tasks) != 1 {
		t.Fatalf("tasks=%d want 1", len(ans.Tasks))
	}
	task := ans.Tasks[0]
	if len(task.Models) != 1 {
		t.Fatalf("model rows=%d want 1: %+v", len(task.Models), task.Models)
	}
	m := task.Models[0]
	if m.ReportedModel != "gateway/rewritten-model" {
		t.Fatalf("reported_model=%q", m.ReportedModel)
	}
	if m.ServedModel != nil || m.ServedEffort != nil {
		t.Fatalf("served fields must be null without same-request proof: %+v", m)
	}
	if m.RequestedModel != nil || m.RequestedEffort != nil {
		t.Fatalf("requested fields must be null without request-target evidence: %+v", m)
	}
	if m.Evidence != "none" {
		t.Fatalf("evidence=%q want none", m.Evidence)
	}
	if b, err := json.Marshal(m); err != nil || !strings.Contains(string(b), `"served_model":null`) {
		t.Fatalf("model JSON must encode served_model null: %s err=%v", b, err)
	}
	// Detail request row carries the same strict nulls.
	detail, err := d.buildTaskDetail(context.Background(), "t1", usageTaskQuery{Days: 7}, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Requests) != 1 {
		t.Fatalf("requests=%d", len(detail.Requests))
	}
	req := detail.Requests[0]
	if req.ServedModel != nil || req.ServedEffort != nil {
		t.Fatalf("detail served must be null: %+v", req)
	}
	if req.RequestedModel != nil || req.RequestedEffort != nil {
		t.Fatalf("detail requested must be null: %+v", req)
	}
	if req.Evidence != "none" {
		t.Fatalf("detail evidence=%q want none", req.Evidence)
	}
	if b, err := json.Marshal(detail); err != nil {
		t.Fatal(err)
	} else {
		s := string(b)
		for _, want := range []string{`"served_model":null`, `"served_effort":null`, `"requested_model":null`, `"evidence":"none"`} {
			if !strings.Contains(s, want) {
				t.Fatalf("detail JSON missing %s: %s", want, s)
			}
		}
	}
	if len(detail.Attempts) != 1 {
		t.Fatalf("attempts=%d want 1", len(detail.Attempts))
	}
	att := detail.Attempts[0]
	if att.Served.Model != nil || att.Served.Effort != nil || att.Served.Evidence != "none" {
		t.Fatalf("attempt served must be explicit null/none: %+v", att.Served)
	}
	if att.Requested.Model != nil || att.Requested.Effort != nil {
		t.Fatalf("attempt requested must be null: %+v", att.Requested)
	}
}
