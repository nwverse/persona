package rolepipeline

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// RouteHostAdapter implements RouteHost and RecoverHost from injected functions, so the manager root package keeps
// only the Service-specific closures and the route bodies stay in this component.
type RouteHostAdapter struct {
	HandleTodoAndTaskFn  func(todoRoute, taskRoute string, fn http.HandlerFunc)
	HandleFn             func(pattern string, fn http.HandlerFunc)
	FullRoleFn           func(r *http.Request) bool
	EnabledFn            func(ctx context.Context) bool
	LoadFn               func(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error)
	EnsureTodosLoadedFn  func(ctx context.Context) error
	TodoOpenFn           func(ctx context.Context, todoID string) bool
	CreateDocumentFn     func(ctx context.Context, todoID string, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error)
	BeginPersonalFn      func(ctx context.Context, todoID string, p *assistantwire.RolePipeline, device string) (*assistantwire.RolePipeline, error)
	DispatchFn           func(ctx context.Context, todoID string, p *assistantwire.RolePipeline) error
	MarkReviewFn         func(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error
	SaveFn               func(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error)
	ReleaseSeatsFn       func(ctx context.Context, todoID string, seats []assistantwire.RolePipelineVerifySeat)
	ApplyReceiptFn       func(ctx context.Context, todoID string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error)
	HotSwapFn            func(ctx context.Context, todoID string, in assistantwire.RolePipelineHotSwapRequest, now time.Time) (*assistantwire.RolePipeline, error)
	ResumeFn             func(ctx context.Context, todoID string, now time.Time) (*assistantwire.RolePipeline, error)
	CollaborationRolesFn func(ctx context.Context) []assistantwire.CollaborationRole
	PersonalAgentsFn     func(ctx context.Context) []assistantwire.RolePersonalAgent
	CurrentMachineFn     func(todoID string) string
	ProjectFn            func(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) *assistantwire.RolePipelineSummary
	LangFn               func(ctx context.Context) string
	TaskFactsFn          func(ctx context.Context, todoID string) TaskFacts
	AgentsFn             func(ctx context.Context, todoID string) []proto.Session
	RetryStartFn         func(ctx context.Context, todoID string) (bool, error)
	RedispatchFn         func(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error
	RedispatchKeyedFn    func(ctx context.Context, todoID string, p *assistantwire.RolePipeline, key string, now time.Time) error
	NudgeReceiptFn       func(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error
	NotifySupervisorFn   func(ctx context.Context, todoID string, p *assistantwire.RolePipeline, key, note string, now time.Time) error
	SkipReviewFn         func(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error
}

func (h *RouteHostAdapter) HandleTodoAndTask(todoRoute, taskRoute string, fn http.HandlerFunc) {
	h.HandleTodoAndTaskFn(todoRoute, taskRoute, fn)
}
func (h *RouteHostAdapter) Handle(pattern string, fn http.HandlerFunc) { h.HandleFn(pattern, fn) }
func (h *RouteHostAdapter) FullRole(r *http.Request) bool              { return h.FullRoleFn(r) }
func (h *RouteHostAdapter) Enabled(ctx context.Context) bool           { return h.EnabledFn(ctx) }
func (h *RouteHostAdapter) Load(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error) {
	return h.LoadFn(ctx, todoID)
}
func (h *RouteHostAdapter) EnsureTodosLoaded(ctx context.Context) error {
	return h.EnsureTodosLoadedFn(ctx)
}
func (h *RouteHostAdapter) TodoOpen(ctx context.Context, todoID string) bool {
	return h.TodoOpenFn(ctx, todoID)
}
func (h *RouteHostAdapter) CreateDocument(ctx context.Context, todoID string, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.CreateDocumentFn(ctx, todoID, in, now)
}
func (h *RouteHostAdapter) BeginPersonal(ctx context.Context, todoID string, p *assistantwire.RolePipeline, device string) (*assistantwire.RolePipeline, error) {
	return h.BeginPersonalFn(ctx, todoID, p, device)
}
func (h *RouteHostAdapter) Dispatch(ctx context.Context, todoID string, p *assistantwire.RolePipeline) error {
	return h.DispatchFn(ctx, todoID, p)
}
func (h *RouteHostAdapter) MarkReview(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error {
	return h.MarkReviewFn(ctx, todoID, p, now)
}
func (h *RouteHostAdapter) Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.SaveFn(ctx, p, expected, now)
}
func (h *RouteHostAdapter) ReleaseSeats(ctx context.Context, todoID string, seats []assistantwire.RolePipelineVerifySeat) {
	h.ReleaseSeatsFn(ctx, todoID, seats)
}
func (h *RouteHostAdapter) ApplyReceipt(ctx context.Context, todoID string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	return h.ApplyReceiptFn(ctx, todoID, in, expected, now)
}
func (h *RouteHostAdapter) HotSwap(ctx context.Context, todoID string, in assistantwire.RolePipelineHotSwapRequest, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.HotSwapFn(ctx, todoID, in, now)
}
func (h *RouteHostAdapter) Resume(ctx context.Context, todoID string, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.ResumeFn(ctx, todoID, now)
}
func (h *RouteHostAdapter) CollaborationRoles(ctx context.Context) []assistantwire.CollaborationRole {
	return h.CollaborationRolesFn(ctx)
}
func (h *RouteHostAdapter) PersonalAgents(ctx context.Context) []assistantwire.RolePersonalAgent {
	return h.PersonalAgentsFn(ctx)
}
func (h *RouteHostAdapter) CurrentMachine(todoID string) string { return h.CurrentMachineFn(todoID) }
func (h *RouteHostAdapter) Project(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) *assistantwire.RolePipelineSummary {
	return h.ProjectFn(ctx, todoID, p, now)
}
func (h *RouteHostAdapter) Lang(ctx context.Context) string { return h.LangFn(ctx) }
func (h *RouteHostAdapter) TaskFacts(ctx context.Context, todoID string) TaskFacts {
	facts := h.TaskFactsFn(ctx, todoID)
	if h.AgentsFn != nil {
		if p, err := h.Load(ctx, todoID); err == nil && p != nil {
			facts.SessionActive = HasActiveSession(p, h.AgentsFn(ctx, todoID), time.Now().UTC())
		}
	}
	return facts
}
func (h *RouteHostAdapter) RetryStart(ctx context.Context, todoID string) (bool, error) {
	return h.RetryStartFn(ctx, todoID)
}
func (h *RouteHostAdapter) Redispatch(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error {
	if h.RedispatchFn != nil {
		return h.RedispatchFn(ctx, todoID, p, now)
	}
	if h.RedispatchKeyedFn != nil {
		return h.RedispatchKeyedFn(ctx, todoID, p, "", now)
	}
	return nil
}

// RedispatchWithKey redispaches a recovered stage with its stable idempotency key, when the host supports it.
func (h *RouteHostAdapter) RedispatchWithKey(ctx context.Context, todoID string, p *assistantwire.RolePipeline, key string, now time.Time) error {
	if h.RedispatchKeyedFn != nil {
		return h.RedispatchKeyedFn(ctx, todoID, p, key, now)
	}
	return h.RedispatchFn(ctx, todoID, p, now)
}
func (h *RouteHostAdapter) NudgeReceipt(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error {
	return h.NudgeReceiptFn(ctx, todoID, p, now)
}
func (h *RouteHostAdapter) NotifySupervisor(ctx context.Context, todoID string, p *assistantwire.RolePipeline, key, note string, now time.Time) error {
	return h.NotifySupervisorFn(ctx, todoID, p, key, note, now)
}
func (h *RouteHostAdapter) SkipReview(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error {
	return h.SkipReviewFn(ctx, todoID, p, now)
}

// SummaryForTask projects p with the task's facts and, only while the pipeline observes a live stage, its agents.
func SummaryForTask(p *assistantwire.RolePipeline, now time.Time, facts TaskFacts, agents func() []proto.Session) *assistantwire.RolePipelineSummary {
	if p == nil {
		return nil
	}
	var live []proto.Session
	if ObservesLive(p) || p.State == assistantwire.RolePipelineNeedsUser {
		if agents != nil {
			live = agents()
		}
	}
	return SummaryWithFacts(p, live, now, facts)
}

// RequireTodo looks up todoID and returns ErrNotFound when lookup has no value.
func RequireTodo[T any](lookup func(string) (T, bool), id string, fn func(T) (*assistantwire.RolePipeline, error)) (*assistantwire.RolePipeline, error) {
	t, ok := lookup(id)
	if !ok {
		return nil, ErrNotFound
	}
	return fn(t)
}

// RequireTodoLoaded looks up todoID, loads todos once when absent, and returns missing with a store that has no todo
// source (storeless manager).
func RequireTodoLoaded[T any](ctx context.Context, id string, lookup func(string) (T, bool), ensure func(context.Context) error, hasStore func() bool, missing error) (T, error) {
	var zero T
	if t, ok := lookup(id); ok {
		return t, nil
	}
	if err := ensure(ctx); err != nil {
		return zero, err
	}
	if t, ok := lookup(id); ok {
		return t, nil
	}
	if !hasStore() {
		return zero, nil
	}
	return zero, missing
}

// WithTodo runs fn with todoID's value when lookup has one.
func WithTodo[T any](lookup func(string) (T, bool), id string, fn func(T)) {
	if t, ok := lookup(id); ok {
		fn(t)
	}
}

// TodoResult is fn(t) when lookup has todoID, otherwise missing.
func TodoResult[T, R any](lookup func(string) (T, bool), id string, fn func(T) R, missing R) R {
	t, ok := lookup(id)
	if !ok {
		return missing
	}
	return fn(t)
}

// RetryStartResult normalizes a non-retryable start error into a non-started result.
func RetryStartResult(started bool, err error, ignored ...error) (bool, error) {
	for _, e := range ignored {
		if errors.Is(err, e) {
			return false, nil
		}
	}
	return started, err
}

// NudgeReceiptFor sends the manual reminder and arms the next automatic reminder when the reminder succeeds.
func NudgeReceiptFor(ctx context.Context, id string, p *assistantwire.RolePipeline, lang string, now time.Time, host DeliveryHost, load func(context.Context, string) (*assistantwire.RolePipeline, error)) error {
	if err := SendReceiptNudge(ctx, host, p, lang, now); err != nil {
		return err
	}
	if cur, err := load(ctx, id); err == nil && cur != nil {
		ScheduleReceiptNudge(ctx, host, cur)
	}
	return nil
}

// NotifySupervisorFor validates the handoff supervisor and queues the idempotent supervisor signal. A dropped or
// unqueued notification is returned as an error so the caller never records the handoff as notified.
func NotifySupervisorFor(ctx context.Context, id string, p *assistantwire.RolePipeline, key, note string, now time.Time, lang string, supervisor func(string) string, signal func(id, key, detail string, at time.Time) error) error {
	if sup := supervisor(id); sup == "" || p.Supervisor == "" || sup != p.Supervisor {
		return localizedErr(ErrNotAllowed, lang, "assistant-role_pipeline.err_no_supervisor")
	}
	sigKey, detail := SupervisorHandoffSignal(id, key, note)
	if err := signal(id, sigKey, detail, now); err != nil {
		return localizedErr(ErrSupervisorNotify, lang, "assistant-role_pipeline.err_supervisor_notify_failed")
	}
	return nil
}
