package rolepipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const rolePipelineBodyMost = 64 << 10

// RouteHost is the manager side of the collaboration pipeline routes. The root package implements these narrow
// operations with its Service; the route bodies stay in this component.
type RouteHost interface {
	HandleTodoAndTask(todoRoute, taskRoute string, fn http.HandlerFunc)
	Handle(pattern string, fn http.HandlerFunc)
	FullRole(r *http.Request) bool
	Enabled(ctx context.Context) bool
	Load(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error)
	EnsureTodosLoaded(ctx context.Context) error
	TodoOpen(ctx context.Context, todoID string) bool
	CreateDocument(ctx context.Context, todoID string, in assistantwire.RolePipelineStartRequest, now time.Time) (*assistantwire.RolePipeline, error)
	BeginPersonal(ctx context.Context, todoID string, p *assistantwire.RolePipeline, device string) (*assistantwire.RolePipeline, error)
	Dispatch(ctx context.Context, todoID string, p *assistantwire.RolePipeline) error
	MarkReview(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) error
	Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error)
	ReleaseSeats(ctx context.Context, todoID string, seats []assistantwire.RolePipelineVerifySeat)
	ApplyReceipt(ctx context.Context, todoID string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error)
	HotSwap(ctx context.Context, todoID string, in assistantwire.RolePipelineHotSwapRequest, now time.Time) (*assistantwire.RolePipeline, error)
	Resume(ctx context.Context, todoID string, now time.Time) (*assistantwire.RolePipeline, error)
	CollaborationRoles(ctx context.Context) []assistantwire.CollaborationRole
	PersonalAgents(ctx context.Context) []assistantwire.RolePersonalAgent
	CurrentMachine(todoID string) string
	Project(ctx context.Context, todoID string, p *assistantwire.RolePipeline, now time.Time) *assistantwire.RolePipelineSummary
	RecoverHost
}

// RegisterRoutes installs the collaboration pipeline HTTP routes on the manager.
func RegisterRoutes(s RouteHost, sanitizeDevice func(string) string) {
	s.HandleTodoAndTask(assistantwire.RouteTodoRolePipelineDispatch, assistantwire.RouteTaskRolePipelineDispatch, func(w http.ResponseWriter, r *http.Request) {
		device := DispatchDevice(r, sanitizeDevice)
		if device == "" {
			apierr.Write(w, http.StatusForbidden, requestrole.ErrAnswerOnly)
			return
		}
		ctx := r.Context()
		if !s.Enabled(ctx) {
			WriteHTTPError(w, ErrOff)
			return
		}
		var in struct {
			Revision int64 `json:"expected_revision"`
		}
		if err := decodeRoleBody(w, r, &in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := s.EnsureTodosLoaded(ctx); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		id := r.PathValue("id")
		p, err := s.Load(ctx, id)
		if err != nil {
			WriteHTTPError(w, err)
			return
		}
		if !s.TodoOpen(ctx, id) || !PersonalStage(p) || p.Revision != in.Revision || p.PersonalTurn == nil || p.PersonalTurn.ID != "" {
			WriteHTTPError(w, ErrConflict)
			return
		}
		saved, err := s.BeginPersonal(ctx, id, p, device)
		if err != nil {
			WriteHTTPError(w, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: saved})
	})
	s.HandleTodoAndTask(assistantwire.RouteTodoRolePipeline, assistantwire.RouteTaskRolePipeline, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot read a pipeline"))
			return
		}
		if !s.Enabled(r.Context()) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", ErrOff)
			return
		}
		p, err := s.Load(r.Context(), r.PathValue("id"))
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if p == nil {
			apierr.WriteCode(w, http.StatusNotFound, "pipeline_not_found", ErrNotFound)
			return
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: p,
			Summary: s.Project(r.Context(), r.PathValue("id"), p, time.Now())})
	})
	s.HandleTodoAndTask(assistantwire.RouteTodoRolePipelineStart, assistantwire.RouteTaskRolePipelineStart, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change a pipeline"))
			return
		}
		ctx := r.Context()
		if !s.Enabled(ctx) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", ErrOff)
			return
		}
		var in assistantwire.RolePipelineStartRequest
		if err := decodeRoleBody(w, r, &in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := s.EnsureTodosLoaded(ctx); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		id := r.PathValue("id")
		if !s.TodoOpen(ctx, id) {
			apierr.WriteCode(w, http.StatusConflict, "todo_not_open", errors.New("the to-do is not open"))
			return
		}
		now := time.Now()
		p, err := s.CreateDocument(ctx, id, in, now)
		if err == nil {
			if PersonalStage(p) {
				p, err = s.BeginPersonal(ctx, id, p, DispatchDevice(r, sanitizeDevice))
			} else {
				err = s.Dispatch(ctx, id, p)
			}
		}
		if err != nil {
			WriteHTTPError(w, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: p, Summary: s.Project(ctx, id, p, now)})
	})
	s.HandleTodoAndTask(assistantwire.RouteTodoRolePipelineReceipt, assistantwire.RouteTaskRolePipelineReceipt, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change a pipeline"))
			return
		}
		ctx := r.Context()
		if !s.Enabled(ctx) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", ErrOff)
			return
		}
		var in assistantwire.RolePipelineReceiptRequest
		if err := decodeRoleBody(w, r, &in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := s.EnsureTodosLoaded(ctx); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		id := r.PathValue("id")
		now := time.Now()
		saved, decision, err := s.ApplyReceipt(ctx, id, in.Receipt, in.ExpectedRevision, now)
		// Only a matching, already committed receipt may retry the ledger write. Keep revision conflicts intact.
		if errors.Is(err, ErrInvalid) && matchesFinalReport(saved, in.Receipt) {
			decision = assistantwire.RolePipelineDecision{Accepted: true, WaitReview: true, State: saved.State, NextStage: saved.Current}
			err = nil
		}
		if err != nil {
			WriteHTTPError(w, err)
			return
		}
		if decision.WaitReview {
			if err := s.MarkReview(ctx, id, saved, now); err != nil {
				WriteHTTPError(w, fmt.Errorf("receipt recorded, but review could not be started: %w", err))
				return
			}
		}
		if decision.Rework || (decision.Accepted && !decision.Waiting && decision.State == assistantwire.RolePipelineRunning) {
			if err := s.Dispatch(ctx, id, saved); err != nil {
				WriteHTTPError(w, fmt.Errorf("receipt recorded, but the next stage could not be dispatched: %w", err))
				return
			}
		}
		if cur, lerr := s.Load(ctx, id); lerr == nil && cur != nil {
			saved = cur
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: saved, Decision: &decision, Summary: s.Project(ctx, id, saved, now)})
	})
	s.HandleTodoAndTask(assistantwire.RouteTodoRolePipelineHotSwap, assistantwire.RouteTaskRolePipelineHotSwap, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change a pipeline"))
			return
		}
		ctx := r.Context()
		if !s.Enabled(ctx) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", ErrOff)
			return
		}
		var in assistantwire.RolePipelineHotSwapRequest
		if err := decodeRoleBody(w, r, &in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := s.EnsureTodosLoaded(ctx); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		id := r.PathValue("id")
		now := time.Now()
		p, err := s.HotSwap(ctx, id, in, now)
		if err != nil {
			WriteHTTPError(w, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: p, Summary: s.Project(ctx, id, p, now)})
	})
	s.HandleTodoAndTask(assistantwire.RouteTodoRolePipelineResume, assistantwire.RouteTaskRolePipelineResume, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change a pipeline"))
			return
		}
		ctx := r.Context()
		if !s.Enabled(ctx) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", ErrOff)
			return
		}
		if err := s.EnsureTodosLoaded(ctx); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		id := r.PathValue("id")
		if !s.TodoOpen(ctx, id) {
			apierr.WriteCode(w, http.StatusConflict, "todo_not_open", errors.New("the to-do is not open"))
			return
		}
		p, err := s.Resume(ctx, id, time.Now())
		if err != nil {
			WriteHTTPError(w, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: p})
	})
	s.HandleTodoAndTask(assistantwire.RouteTodoRolePipelineCancel, assistantwire.RouteTaskRolePipelineCancel, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change a pipeline"))
			return
		}
		ctx := r.Context()
		if !s.Enabled(ctx) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", ErrOff)
			return
		}
		var in struct {
			ExpectedRevision int64  `json:"expected_revision"`
			IdempotencyKey   string `json:"idempotency_key"`
		}
		if r.ContentLength != 0 {
			if err := decodeRoleBody(w, r, &in); err != nil && !errors.Is(err, io.EOF) {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
		}
		if err := s.EnsureTodosLoaded(ctx); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		id := r.PathValue("id")
		lang := s.Lang(ctx)
		key := textfmt.Clip(textfmt.OneLine(in.IdempotencyKey), 200)
		var saved *assistantwire.RolePipeline
		var replayed bool
		for attempt := 0; attempt < 6; attempt++ {
			now := time.Now()
			p, err := s.Load(ctx, id)
			if err != nil {
				apierr.Write(w, http.StatusServiceUnavailable, err)
				return
			}
			if p == nil {
				apierr.WriteCode(w, http.StatusNotFound, "pipeline_not_found", ErrNotFound)
				return
			}
			if key != "" && p.State == assistantwire.RolePipelineCancelled && p.CancelKey == key {
				saved, replayed = p, true
				break
			}
			if in.ExpectedRevision != 0 && p.Revision != in.ExpectedRevision {
				WriteHTTPError(w, staleRevisionErr(lang))
				return
			}
			if p.State == assistantwire.RolePipelinePendingReview || p.State == assistantwire.RolePipelineCompleted || p.State == assistantwire.RolePipelineCancelled {
				apierr.WriteCode(w, http.StatusConflict, "pipeline_not_running", errors.New("the pipeline is not running"))
				return
			}
			next := Clone(p)
			next.State = assistantwire.RolePipelineCancelled
			next.ClosedReason, next.ClosedAt = assistantwire.RolePipelineClosedTaskCancelled, now
			next.CancelKey = key
			// Keep any in-flight start delivery claim so FinishDelivery/ReconcileDelivery can still reconcile and
			// release the worker under its original idempotency key.
			next.PersonalTurn, next.ReceiptNudge = nil, nil
			next.HandedOffToSupervisor, next.HandoffPriorState, next.HandoffNote, next.Supervisor, next.HandoffNotifiedAt = false, "", "", "", time.Time{}
			next.UpdatedAt = now
			saved, err = s.Save(ctx, next, p.Revision, now)
			if errors.Is(err, ErrConflict) {
				if key != "" {
					if cur, lerr := s.Load(ctx, id); lerr == nil && cur != nil && cur.State == assistantwire.RolePipelineCancelled && cur.CancelKey == key {
						saved, replayed = cur, true
						break
					}
				}
				if in.ExpectedRevision != 0 {
					WriteHTTPError(w, staleRevisionErr(lang))
					return
				}
				continue
			}
			if err != nil {
				WriteHTTPError(w, err)
				return
			}
			break
		}
		if saved == nil {
			WriteHTTPError(w, ErrConflict)
			return
		}
		// Release verification seats for both the first cancel and an idempotent replay whose earlier release may
		// not have completed.
		if saved.Current >= 0 && saved.Current < len(saved.Stages) {
			s.ReleaseSeats(ctx, id, saved.Stages[saved.Current].VerifySeats)
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: saved, Replayed: replayed, Summary: s.Project(ctx, id, saved, time.Now())})
	})
	s.HandleTodoAndTask(assistantwire.RouteTodoRolePipelineRecover, assistantwire.RouteTaskRolePipelineRecover, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change a pipeline"))
			return
		}
		ctx := r.Context()
		if !s.Enabled(ctx) {
			apierr.WriteCode(w, http.StatusConflict, "collaboration_roles_off", ErrOff)
			return
		}
		var in assistantwire.RolePipelineRecoverRequest
		if err := decodeRoleBody(w, r, &in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := s.EnsureTodosLoaded(ctx); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		now := time.Now()
		id := r.PathValue("id")
		saved, replayed, err := Recover(ctx, s, id, in, now)
		if err != nil {
			WriteHTTPError(w, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.RolePipelineResponse{Pipeline: saved, Replayed: replayed,
			Summary: s.Project(ctx, id, saved, now)})
	})
	s.Handle(assistantwire.RouteTodoRolePipelineRoleCatalog, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot read the role catalog"))
			return
		}
		ctx := r.Context()
		out := assistantwire.CollaborationRolesResponse{Roles: s.CollaborationRoles(ctx)}
		if r.URL.Query().Get("personal_agents") == "1" && DispatchDevice(r, sanitizeDevice) != "" && s.Enabled(ctx) {
			out.PersonalAgents = s.PersonalAgents(ctx)
		}
		apierr.WriteJSON(w, out)
	})
	s.Handle(assistantwire.RouteTodoRolePipelineRoleConfig, func(w http.ResponseWriter, r *http.Request) {
		if !s.FullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot change the role catalog"))
			return
		}
		var in assistantwire.CollaborationRolesConfigRequest
		if err := decodeRoleBody(w, r, &in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.CollaborationRolesResponse{Roles: s.CollaborationRoles(r.Context())})
	})
}

func decodeRoleBody(w http.ResponseWriter, r *http.Request, v any) error {
	return reqbody.Decode(w, r, v, rolePipelineBodyMost)
}
