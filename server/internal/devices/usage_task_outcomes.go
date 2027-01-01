package devices

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices/usagestore"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/usageattrib"
)

func parsePositiveInt(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, errors.New("invalid positive integer")
	}
	return n, nil
}

// usageTaskTodoStore is the todo/supervision/work-event/routing read surface that stays on *db.DB.
type usageTaskTodoStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	ListAllTodoAgents(ctx context.Context) ([]db.TodoAgentRow, error)
	ListTodos(ctx context.Context) ([]db.TodoRow, error)
	TodoSupervisionReviewsByIDs(ctx context.Context, todoIDs []string) ([]db.TodoSupervisionRow, error)
	WorkEventsBetween(ctx context.Context, since, until time.Time, kinds []string) ([]db.WorkEvent, error)
	// FirstActiveDispatches returns the true earliest active dispatch for the
	// candidate todos, independent of the query window.
	FirstActiveDispatches(ctx context.Context, todoIDs []string) (map[string]time.Time, error)
	// ModelRoutingsForTodo returns one todo's newest routing decisions
	// (active executions and inactive shadow/trial candidates), newest first.
	// Detail path only; the query is todo_id-indexed and bounded.
	ModelRoutingsForTodo(ctx context.Context, todoID string, limit int) ([]db.ModelRoutingRow, error)
}

type usageTaskBucketStore interface {
	UsageBucketsRange(ctx context.Context, from, to time.Time, machines, models, agents, dirs []string) ([]usagestore.UsageBucketRow, error)
	UsageSessionShardsRange(ctx context.Context, from, to time.Time, machines []string) ([]usagestore.UsageSessionShardRow, error)
}

type usageTaskStoreAdapter struct {
	usageTaskTodoStore
	usageTaskBucketStore
}

// Compile-time check: *db.DB paired with *usagestore.Store satisfies the narrow read surface.
var (
	_ usageTaskTodoStore   = (*db.DB)(nil)
	_ usageTaskBucketStore = (*usagestore.Store)(nil)
	_ usageTaskStore       = usageTaskStoreAdapter{}
)

// usageTaskStore is the data-read surface the task-outcomes handler needs.
// The switch gate itself is the shared usageTaskOutcomesEnabled
// (usage_task_outcomes_gate.go, aligned with the Hub dispatch assembly #33452)
// and reads the same assistant profile through Store.Setting. Production *db.DB
// is adapted with usagestore.StoreOf; tests supply a fake implementing usageTaskStore.
// It is intentionally narrow/read-only.
type usageTaskStore interface {
	usageTaskTodoStore
	usageTaskBucketStore
}

func (d *Devices) usageTaskStore() (usageTaskStore, bool) {
	if d == nil || d.opts.Store == nil {
		return nil, false
	}
	if st, ok := d.opts.Store.(usageTaskStore); ok {
		return st, true
	}
	todoSt, ok := d.opts.Store.(usageTaskTodoStore)
	if !ok {
		return nil, false
	}
	if us := d.resolveUsageStore(); us != nil {
		return usageTaskStoreAdapter{usageTaskTodoStore: todoSt, usageTaskBucketStore: us}, true
	}
	return nil, false
}

// usageTaskQuery is the parsed, validated request parameters.
type usageTaskQuery struct {
	Days       int
	Machines   []string
	Models     []string
	Agents     []string
	ProjectKey string
	TaskID     string
}

func parseUsageTaskQuery(r *http.Request) (usageTaskQuery, error) {
	q := usageTaskQuery{Days: 7}
	v := r.URL.Query()
	if raw := v.Get("days"); raw != "" {
		n, err := parsePositiveInt(raw)
		if err != nil || usageattrib.ValidateDays(n) != nil {
			return q, errors.New("days must be one of 1, 3, 7")
		}
		q.Days = n
	}
	q.Machines = splitCSV(v.Get("machine_id"))
	q.Models = splitCSV(v.Get("model"))
	q.Agents = splitCSV(v.Get("agent"))
	q.ProjectKey = strings.TrimSpace(v.Get("project_key"))
	q.TaskID = strings.TrimSpace(v.Get("task_id"))
	return q, nil
}

func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (d *Devices) usageTaskOutcomeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/usage/task-outcomes", d.handleTaskOutcomes)
	mux.HandleFunc("GET /api/v1/usage/task-outcomes/detail", d.handleTaskOutcomeDetail)
	mux.HandleFunc("GET /api/v1/usage/coverage-gaps", d.handleCoverageGaps)
}

func (d *Devices) handleTaskOutcomes(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !d.usageTaskOutcomesEnabled(ctx) {
		writeErr(w, http.StatusNotFound, errors.New("task outcomes unavailable"))
		return
	}
	q, err := parseUsageTaskQuery(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	loc := d.location()
	from, to, err := usageattrib.DayWindow(time.Now(), loc, q.Days)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	answer, err := d.cachedTaskOutcomes(ctx, q, from, to, loc)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, devicewire.UsageTaskOutcomesReply{Usage: answer})
}

func (d *Devices) handleTaskOutcomeDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !d.usageTaskOutcomesEnabled(ctx) {
		writeErr(w, http.StatusNotFound, errors.New("task outcomes unavailable"))
		return
	}
	todoID := strings.TrimSpace(r.URL.Query().Get("todo_id"))
	if todoID == "" {
		writeErr(w, http.StatusBadRequest, errors.New("todo_id is required"))
		return
	}
	q, err := parseUsageTaskQuery(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	loc := d.location()
	from, to, err := usageattrib.DayWindow(time.Now(), loc, q.Days)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	answer, err := d.cachedTaskDetail(ctx, todoID, q, from, to, loc)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, devicewire.UsageTaskDetailReply{Usage: answer})
}

func (d *Devices) handleCoverageGaps(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !d.usageTaskOutcomesEnabled(ctx) {
		writeErr(w, http.StatusNotFound, errors.New("coverage gaps unavailable"))
		return
	}
	q, err := parseUsageTaskQuery(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	loc := d.location()
	from, to, err := usageattrib.DayWindow(time.Now(), loc, q.Days)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	answer, err := d.cachedCoverageGaps(ctx, q, from, to, loc)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, devicewire.UsageCoverageGapsReply{Usage: answer})
}
