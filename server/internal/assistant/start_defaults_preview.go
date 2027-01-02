package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	dc "github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/startdefaults"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// startDefaultsPreviewRoutes serves POST /api/v1/assistant/start-defaults/preview: what a policy would do for a
// task, read-only. Matching, goal, candidate selection and the effective agent are the same a real start resolves
// (models.FitStartDefaults, startdefaults.GoalSource, models.ChoosePreset, the caller's or candidate's launcher), so a preview never
// advertises a value the start would not set. Nothing is written: no settings change, no task or plan, no Agent
// start, no admission claim, no note. A draft policy in the body is only decoded and validated, never stored, so it
// needs no expires_at; an empty draft previews the no-policy start (it does not clear the stored policy). Registered
// from startDefaultsRoutes (start_defaults_routes.go), same assistant.start_defaults scope and read-allowed role.
func (s *Service) startDefaultsPreviewRoutes() {
	s.handle("POST /api/v1/assistant/start-defaults/preview", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Task struct {
				Machine    string `json:"machine"`
				Role       string `json:"role,omitempty"`
				Readonly   bool   `json:"readonly,omitempty"`
				Supervisor string `json:"supervisor,omitempty"`
				DoneWhen   int    `json:"done_when,omitempty"`
				Origin     string `json:"origin,omitempty"`
				Guest      bool   `json:"guest,omitempty"`
				Workload   string `json:"workload,omitempty"`
				Permission string `json:"permission,omitempty"`
				WorkMode   string `json:"work_mode,omitempty"`
				Direction  string `json:"direction,omitempty"`
				Project    string `json:"project,omitempty"`
				TaskType   string `json:"task_type,omitempty"`
			} `json:"task"`
			Caller struct {
				Launcher  string  `json:"launcher,omitempty"`
				Model     string  `json:"model,omitempty"`
				Tier      string  `json:"tier,omitempty"`
				Effort    string  `json:"effort,omitempty"`
				Ultracode *bool   `json:"ultracode,omitempty"`
				AgyMode   *string `json:"agy_mode,omitempty"`
			} `json:"caller"`
			StartDefaults json.RawMessage `json:"start_defaults,omitempty"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, startdefaults.BodyLimit))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		policy, drafted, err := startdefaults.ReadPolicy(in.StartDefaults)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		ctx := r.Context()
		allowedOrigins := []string{conversationhistory.OriginUser, conversationhistory.OriginChannel, conversationhistory.OriginInbox, conversationhistory.OriginTask, conversationhistory.OriginSpawned, conversationhistory.OriginLarkAgent, conversationhistory.OriginExtension, conversationhistory.OriginWeeklyReview, conversationhistory.OriginAside}
		rawFacts := models.StartFacts{
			Machine: in.Task.Machine, Role: in.Task.Role, Readonly: in.Task.Readonly,
			Supervisor: in.Task.Supervisor, DoneWhen: in.Task.DoneWhen,
			Origin: in.Task.Origin, Guest: in.Task.Guest, Workload: in.Task.Workload,
			Permission: in.Task.Permission, WorkMode: in.Task.WorkMode,
			Direction: in.Task.Direction, Project: in.Task.Project, TaskType: in.Task.TaskType,
		}
		facts, status, err := s.models().NormalizePreviewFacts(ctx, rawFacts, dc.Classes(), allowedOrigins, conversationhistory.OriginInbox)
		if err != nil {
			apierr.Write(w, status, err)
			return
		}
		callerAgyMode, status, err := models.NormalizePreviewAgyMode(in.Caller.AgyMode)
		if err != nil {
			apierr.Write(w, status, err)
			return
		}
		if drafted {
			// A draft is never stored: validate it as the owner's write would, but with no expiry requirement. An empty
			// rules list is the clear operation the PUT accepts, and previewing it must work too: it means the
			// no-policy start, not a validation error, and it leaves the stored policy untouched.
			if !policy.Empty() {
				if err := policy.Check(dc.Classes(), true, time.Now().UTC()); err != nil {
					apierr.Write(w, http.StatusBadRequest, err)
					return
				}
			}
		} else {
			policy = s.settings(ctx).StartDefaults.InForce(time.Now().UTC())
		}
		ids, err := s.startDefaultSeats(ctx, policy)
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if drafted {
			policy = policy.Stored(ids.Fixed)
		}
		policy = policy.Shown(ids.Shown)
		facts.Direction, _ = ids.Current(facts.Direction)
		out, status, err := s.previewStartDefaults(ctx, policy, facts, in.Caller.Launcher, in.Caller.Model, in.Caller.Tier, in.Caller.Effort, in.Caller.Ultracode, callerAgyMode)
		if err != nil {
			var re *rpc.Error
			if errors.As(err, &re) {
				apierr.CallStatus(w, status, err) // keep coded refusals and their structured data
			} else {
				apierr.Write(w, status, err)
			}
			return
		}
		apierr.WriteJSON(w, out)
	})
}

// previewStartDefaults keeps the HTTP-facing facts and the real read-only launch resolve in the root; candidate
// selection, preview fields and validation vocabulary are the models component's start-defaults rules.
func (s *Service) previewStartDefaults(ctx context.Context, policy startdefaults.Policy, facts models.StartFacts, launcher, model, tier, effort string, ultracode *bool, agyMode *string) (map[string]any, int, error) {
	caller := models.StartPick{Launcher: launcher, Model: model, Tier: tier, Effort: effort, Ultracode: ultracode, AgyMode: agyMode}
	return s.models().PreviewStartDefaults(ctx, policy, facts, caller, s.candidateSource(), presetIntN, conversationhistory.OriginInbox,
		func(ctx context.Context, pick models.StartPick) (assistantwire.ResolvedLaunchWire, models.StartAgent, map[string]any, error) {
			task := PlanTask{Machine: facts.Machine, Launcher: pick.Launcher, Model: pick.Model, Tier: pick.Tier, Readonly: facts.Readonly, Permission: pick.Permission}
			resolved, _, fit, params, err := s.resolvePlanTask(ctx, &task, launchadapt.DraftFromTaskPlan, nil)
			return resolved, fit, params, err
		})
}
