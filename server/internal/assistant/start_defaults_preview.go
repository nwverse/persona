package assistant

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/startdefaults"
)

func (s *Service) startDefaultsPreviewRoutes() {
	allowedOrigins := []string{OriginUser, OriginChannel, OriginInbox, OriginTask, OriginSpawned, OriginLarkAgent, OriginExtension, OriginWeeklyReview, OriginAside}
	s.handle("POST /api/v1/assistant/start-defaults/preview", func(w http.ResponseWriter, r *http.Request) {
		startdefaults.ServePreview(w, r, startDefaultsRoles, dispatchClasses, allowedOrigins, OriginInbox, func(ctx context.Context, req startdefaults.PreviewRequest) (map[string]any, int, error) {
			m, ok := s.machineByName(ctx, req.Machine())
			if !ok {
				return nil, http.StatusNotFound, models.ErrUnknownMachine
			}
			policy := s.activeStartDefaults(ctx)
			if req.HasStartDefaults() {
				draft, _, err := parseStartDefaultsBody(req.RawStartDefaults(), true, time.Now().UTC())
				if err != nil {
					return nil, http.StatusBadRequest, err
				}
				policy = &draft
			}
			facts := StartFacts{Machine: m.ID, Role: req.Role(), Readonly: req.Readonly(), Supervisor: req.Supervisor(), DoneWhen: req.DoneWhen(), Origin: req.Origin(), Guest: req.Guest(), Workload: req.Workload(), Permission: req.Permission(), WorkMode: req.WorkMode(), Direction: req.Direction(), Project: req.Project()}
			return s.previewStartDefaults(ctx, policy, facts, req.Launcher(), req.Model(), req.Tier(), req.Effort(), req.Ultracode(), req.AgyMode())
		})
	})
}

func startDefaultsPreviewErrorStatus(err error) int { return startdefaults.PreviewErrorStatus(err) }

func (s *Service) previewStartDefaults(ctx context.Context, policy *StartDefaultsPolicy, facts StartFacts, launcher, model, tier, effort string, ultracode *bool, agyMode *string) (map[string]any, int, error) {
	out := map[string]any{"matched": false}
	var d StartDefaults
	matched := false
	if policy != nil {
		if policy.By != "" {
			out["by"] = policy.By
		}
		d, matched = matchStartDefaults(policy, facts)
	}
	out["matched"] = matched
	callerNamedLaunch := strings.TrimSpace(launcher) != "" || strings.TrimSpace(model) != "" || strings.TrimSpace(tier) != ""
	var source map[string]startCandidate
	var usable []PresetChoice
	var skipped []skippedPreset
	sampled := ""
	if matched && !callerNamedLaunch && len(d.Presets) > 0 {
		if src, err := s.candidateSource().candidates(ctx, facts.Machine, requestedStartCandidateNames(d.Presets)); err != nil {
			out["candidates_error"] = err.Error()
		} else if source = src; true {
			if usable, skipped = usablePresets(d.Presets, source); len(usable) > 0 {
				sampled = weightedPreset(presetIntN, usable).Name
			}
		}
	}
	rawEffort := effort
	previewTask := PlanTask{Machine: facts.Machine, Launcher: launcher, Model: model, Tier: tier, Readonly: facts.Readonly, Permission: facts.Permission}
	if matched && !callerNamedLaunch {
		previewTask.Launcher, previewTask.Model, previewTask.Tier, rawEffort = "", "", sampled, strings.TrimSpace(effort)
	}
	if _, ok := s.machineByName(ctx, facts.Machine); !ok {
		return nil, http.StatusNotFound, models.ErrUnknownMachine
	}
	resolved, _, fit, params, err := s.resolvePlanTask(ctx, &previewTask, launchadapt.DraftFromTaskPlan, nil)
	if err != nil {
		return nil, startDefaultsPreviewErrorStatus(err), err
	}
	if facts.Permission == "" && !facts.Readonly && resolved.EffectiveLegacyMode() == "plan" && fit.SupportsPermissionMode("plan") {
		facts.Permission = "plan"
	}
	agent := fit.Agent
	if err := startdefaults.CheckPreviewEffort(agent, rawEffort, func(a string) []string { return models.ProviderEffortVocab("", a) }); err != nil {
		return nil, http.StatusBadRequest, err
	}
	startdefaults.PreviewGoal(out, d.Goal, matched, agent, facts.DoneWhen, func() bool {
		m, ok := s.machineByName(ctx, facts.Machine)
		return ok && defaultGoalRefusedOn(m, params, fit)
	})
	if !matched {
		return out, http.StatusOK, nil
	}
	ruleIndex := slices.IndexFunc(policy.Rules, func(r StartDefaultsRule) bool { return startDefaultsMatch(r.When, facts) })
	tierEffort := false
	if strings.TrimSpace(tier) != "" {
		if pick, err := s.models().PickTierCandidate(ctx, tier, models.TierFacts{Machine: facts.Machine}); err == nil && pick.Tier.Effort != "" {
			tierEffort = true
		}
	}
	var usableRows, skippedRows []map[string]any
	if !callerNamedLaunch && len(d.Presets) > 0 && source != nil {
		top := topPriorityGroup(usable)
		usableRows, skippedRows = startdefaults.BuildPreviewCandidateRows(len(top), func(i int) (string, int, int, string, string) {
			c := top[i]
			return c.Name, c.Priority, c.Weight, source[c.Name].Launcher, source[c.Name].Agent
		}, sampled, agent, len(skipped), func(i int) (string, string) { return skipped[i].Name, skipped[i].Reason })
	}
	effAgyMode, agyIgnored := resolveStartDefaultsAgyMode(d.AgyMode, facts, agent)
	startdefaults.ApplyPreviewMatchedFields(out, ruleIndex, policy.Rules[ruleIndex].When, d.PlanFirst, agent, d.Effort, d.Ultracode, effAgyMode, agyIgnored, effort, tierEffort, ultracode, agyMode, callerNamedLaunch, len(d.Presets) > 0, usableRows, skippedRows, sampled)
	return out, http.StatusOK, nil
}
