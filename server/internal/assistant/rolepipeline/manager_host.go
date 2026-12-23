package rolepipeline

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ManagerHostAdapter implements ManagerHost from injected functions, keeping the Service wiring in the root package
// small while the pipeline logic stays here.
type ManagerHostAdapter struct {
	OnFn                 func(ctx context.Context) bool
	LoadFn               func(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error)
	LoadReadOnlyFn       func(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error)
	SaveFn               func(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error)
	LogfFn               func(format string, args ...any)
	TitleFn              func(todoID string) string
	NotesFn              func(todoID string) string
	LangFn               func(ctx context.Context) string
	AgentFn              func(todoID string) (machine, session, agent, cwd string, ok bool)
	ConfirmedFn          func(ctx context.Context, todoID string, stage assistantwire.RolePipelineStage) (worker any, mode, planCap string, err error)
	NonGitFn             func(ctx context.Context, todoID string, worker any) bool
	ResolveLaunchFn      func(ctx context.Context, todoID string, d assistantwire.LaunchDraftInput, worker any) (assistantwire.ResolvedLaunchWire, any, error)
	ResolvedLaunchForFn  func(machine, session string) (assistantwire.ResolvedLaunchWire, bool)
	ObservedModeFn       func(machine, session string) string
	CheckWorkerModeFn    func(machine, session, mode, planCap string) error
	ApplyReceiptFn       func(ctx context.Context, todoID string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error)
	NewWorktreeFn        func(ctx context.Context, todoID string, stageIndex int, machine, cwd string) (string, error)
	StartWorkerFn        func(ctx context.Context, todoID string, resolved assistantwire.ResolvedLaunchWire, pick, worker any, prompt, title string, key proto.StartIdempotencyKey) (proto.Session, error)
	DeliveryFn           func(todoID string) DeliveryHost
	DispatchFn           func(ctx context.Context, todoID string, p *assistantwire.RolePipeline) error
	UnknownFn            func(err error) bool
	CollaborationRolesFn func(ctx context.Context) []assistantwire.CollaborationRole
	MaxReworkRoundsFn    func(ctx context.Context) int
	ConnectorFn          func() Connector
	BeginPersonalFn      func(ctx context.Context, todoID string, p *assistantwire.RolePipeline) (*assistantwire.RolePipeline, error)
	ParallelDispatchFn   func(ctx context.Context, todoID string, stageIndex int)
	ResumePlanFn         func(ctx context.Context, todoID string, p *assistantwire.RolePipeline)
	MarkReviewStateFn    func(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error
	RedispatchFn         func(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error
}

func (h *ManagerHostAdapter) On(ctx context.Context) bool { return h.OnFn(ctx) }
func (h *ManagerHostAdapter) Load(ctx context.Context, id string) (*assistantwire.RolePipeline, error) {
	return h.LoadFn(ctx, id)
}
func (h *ManagerHostAdapter) LoadReadOnly(ctx context.Context, id string) (*assistantwire.RolePipeline, error) {
	return h.LoadReadOnlyFn(ctx, id)
}
func (h *ManagerHostAdapter) Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.SaveFn(ctx, p, expected, now)
}
func (h *ManagerHostAdapter) Logf(format string, args ...any) { h.LogfFn(format, args...) }
func (h *ManagerHostAdapter) Title(id string) string          { return h.TitleFn(id) }
func (h *ManagerHostAdapter) Notes(id string) string          { return h.NotesFn(id) }
func (h *ManagerHostAdapter) Lang(ctx context.Context) string { return h.LangFn(ctx) }
func (h *ManagerHostAdapter) Agent(id string) (machine, session, agent, cwd string, ok bool) {
	return h.AgentFn(id)
}
func (h *ManagerHostAdapter) Confirmed(ctx context.Context, id string, stage assistantwire.RolePipelineStage) (any, string, string, error) {
	return h.ConfirmedFn(ctx, id, stage)
}
func (h *ManagerHostAdapter) NonGit(ctx context.Context, id string, worker any) bool {
	return h.NonGitFn(ctx, id, worker)
}
func (h *ManagerHostAdapter) ResolveLaunch(ctx context.Context, id string, d assistantwire.LaunchDraftInput, worker any) (assistantwire.ResolvedLaunchWire, any, error) {
	return h.ResolveLaunchFn(ctx, id, d, worker)
}
func (h *ManagerHostAdapter) ResolvedLaunchFor(machine, session string) (assistantwire.ResolvedLaunchWire, bool) {
	return h.ResolvedLaunchForFn(machine, session)
}
func (h *ManagerHostAdapter) ObservedMode(machine, session string) string {
	return h.ObservedModeFn(machine, session)
}
func (h *ManagerHostAdapter) CheckWorkerMode(machine, session, mode, planCap string) error {
	return h.CheckWorkerModeFn(machine, session, mode, planCap)
}
func (h *ManagerHostAdapter) ApplyReceipt(ctx context.Context, id string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	return h.ApplyReceiptFn(ctx, id, in, expected, now)
}
func (h *ManagerHostAdapter) NewWorktree(ctx context.Context, id string, stageIndex int, machine, cwd string) (string, error) {
	return h.NewWorktreeFn(ctx, id, stageIndex, machine, cwd)
}
func (h *ManagerHostAdapter) StartWorker(ctx context.Context, id string, resolved assistantwire.ResolvedLaunchWire, pick, worker any, prompt, title string, key proto.StartIdempotencyKey) (proto.Session, error) {
	return h.StartWorkerFn(ctx, id, resolved, pick, worker, prompt, title, key)
}
func (h *ManagerHostAdapter) Delivery(id string) DeliveryHost { return h.DeliveryFn(id) }
func (h *ManagerHostAdapter) Dispatch(ctx context.Context, id string, p *assistantwire.RolePipeline) error {
	return h.DispatchFn(ctx, id, p)
}
func (h *ManagerHostAdapter) Unknown(err error) bool { return h.UnknownFn(err) }
func (h *ManagerHostAdapter) CollaborationRoles(ctx context.Context) []assistantwire.CollaborationRole {
	return h.CollaborationRolesFn(ctx)
}
func (h *ManagerHostAdapter) MaxReworkRounds(ctx context.Context) int {
	return h.MaxReworkRoundsFn(ctx)
}
func (h *ManagerHostAdapter) Connector() Connector { return h.ConnectorFn() }
func (h *ManagerHostAdapter) BeginPersonal(ctx context.Context, id string, p *assistantwire.RolePipeline) (*assistantwire.RolePipeline, error) {
	return h.BeginPersonalFn(ctx, id, p)
}
func (h *ManagerHostAdapter) ParallelDispatch(ctx context.Context, id string, stageIndex int) {
	h.ParallelDispatchFn(ctx, id, stageIndex)
}
func (h *ManagerHostAdapter) ResumePlan(ctx context.Context, id string, p *assistantwire.RolePipeline) {
	h.ResumePlanFn(ctx, id, p)
}
func (h *ManagerHostAdapter) MarkReviewState(ctx context.Context, id string, p *assistantwire.RolePipeline, now time.Time) error {
	return h.MarkReviewStateFn(ctx, id, p, now)
}
func (h *ManagerHostAdapter) Redispatch(ctx context.Context, id string, p *assistantwire.RolePipeline, now time.Time) error {
	return h.RedispatchFn(ctx, id, p, now)
}
