package dispatchcontrol

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// InitialTask is the scalar projection of the root PlanTask the initial
// dispatch snapshot needs.
type InitialTask struct {
	PlanID       string
	PlanIndex    int
	TodoID       string
	TaskType     string
	Tier         string
	Model        string
	Launcher     string
	Effort       string
	Channel      string
	Runtime      string
	Pool         string
	RolePipeline bool
	StartOpID    string
	Run          *db.TodoRun
}

// InitialPlan is the saved plan projection used for kind resolution.
type InitialPlan struct {
	State string
	ID    string
	Tasks []SavedPlanTask
}

// InitialDeps are the root-owned reads and side effects Start needs.
type InitialDeps struct {
	Ext     any
	Store   any
	Load    func(context.Context, string) (InitialPlan, error)
	ReadRun func(context.Context, string) (*db.TodoRun, error)
	Mode    func(context.Context) (string, error)
	Profile func(context.Context) (*assistantwire.ModelProfile, error)
	Emit    func(string, string, string, map[string]any)
	SetKey  func(string)
}

// StartObserveGuard reports whether the initial dispatch observation should be
// installed for this start attempt: first try, not a reconnect replay or
// handoff/reuse, and a to-do is present.
func StartObserveGuard(firstTry, retry, reconnectReplay bool, handoffID, reuseTodo, todoID string) bool {
	return firstTry && !retry && !reconnectReplay && handoffID == "" && reuseTodo == "" && todoID != ""
}

// Initial runs the plan-start dispatch observation. It returns the observe
// callback the start path invokes after a successful launch. The action key is
// reported through SetKey exactly when the snapshot commits, as before.
func StartInitial(ctx context.Context, t InitialTask, d InitialDeps) func(string, string, string, string) {
	if t.PlanID == "" || t.Run == nil || d.Ext == nil || t.StartOpID != "" {
		return nil
	}
	return Start(ctx, d.Ext, t.Tier, nil, d.Mode, func(ctx context.Context, c Config) (Snapshot, error) {
		p, err := d.Load(ctx, t.PlanID)
		if err != nil {
			return Snapshot{}, err
		}
		var saved *SavedPlanTask
		if t.PlanIndex >= 0 && t.PlanIndex < len(p.Tasks) {
			saved = &p.Tasks[t.PlanIndex]
		}
		q, err := StartSnapshot(ctx, d.Store, c, t.TodoID, t.PlanID,
			PlanKind(p.State, p.ID, t.PlanID, t.PlanIndex, t.TodoID, t.TaskType, saved),
			PlanLocked(t.Model, t.Launcher, t.Effort, t.Channel, t.Runtime, t.Pool, t.RolePipeline),
			t.Run, d.ReadRun, d.Profile)
		if err == nil && d.SetKey != nil {
			d.SetKey(q.Key)
		}
		return q, err
	}, d.Emit, nil)
}
