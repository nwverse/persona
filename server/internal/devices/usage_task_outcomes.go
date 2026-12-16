package devices

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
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

// Compile-time check: *db.DB satisfies the narrow read surface.
var _ usageTaskStore = (*db.DB)(nil)

// usageTaskSetting is the one field of the assistant settings profile the
// task-outcomes switch reads. The Hub assembly registers the setting into
// GET /api/v1/assistant; this backend only reads the same Store value and
// never owns the key. Missing/unknown/read-failure all mean off.
type usageTaskSetting struct {
	UsageTaskOutcomes bool `json:"usage_task_outcomes"`
}

// usageTaskStore is the read surface the task-outcomes handler needs. *db.DB
// satisfies it; tests supply a fake. It is intentionally narrow and read-only.
type usageTaskStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	UsageBucketsRange(ctx context.Context, from, to time.Time, machines, models, agents, dirs []string) ([]db.UsageBucketRow, error)
	ListAllTodoAgents(ctx context.Context) ([]db.TodoAgentRow, error)
	ListTodos(ctx context.Context) ([]db.TodoRow, error)
	ListTodoSupervision(ctx context.Context) ([]db.TodoSupervisionRow, error)
	WorkEventsBetween(ctx context.Context, since, until time.Time, kinds []string) ([]db.WorkEvent, error)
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

// usageTaskEnabled reads the switch. Any error or absence fails closed (off).
func (d *Devices) usageTaskEnabled(ctx context.Context) bool {
	st, ok := d.opts.Store.(usageTaskStore)
	if !ok {
		return false
	}
	var cfg usageTaskSetting
	ok2, err := st.Setting(ctx, "assistant", &cfg)
	if err != nil || !ok2 {
		return false
	}
	return cfg.UsageTaskOutcomes
}

func (d *Devices) usageTaskOutcomeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/usage/task-outcomes", d.handleTaskOutcomes)
	mux.HandleFunc("GET /api/v1/usage/task-outcomes/detail", d.handleTaskOutcomeDetail)
	mux.HandleFunc("GET /api/v1/usage/coverage-gaps", d.handleCoverageGaps)
}

func (d *Devices) handleTaskOutcomes(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !d.usageTaskEnabled(ctx) {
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
	answer, err := d.buildTaskOutcomes(ctx, q, from, to, loc)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, devicewire.UsageTaskOutcomesReply{Usage: answer})
}

func (d *Devices) handleTaskOutcomeDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !d.usageTaskEnabled(ctx) {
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
	answer, err := d.buildTaskDetail(ctx, todoID, q, from, to)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, devicewire.UsageTaskDetailReply{Usage: answer})
}

func (d *Devices) handleCoverageGaps(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !d.usageTaskEnabled(ctx) {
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
	answer, err := d.buildCoverageGaps(ctx, q, from, to, loc)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, devicewire.UsageCoverageGapsReply{Usage: answer})
}
