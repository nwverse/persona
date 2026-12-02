package assistant

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// A scheduled task's tier (#20809). Like a plan task's (PlanTask.Tier) it names a tier of the model profile in use
// instead of a launcher and model, and every run resolves it again through the picker each start on a tier goes
// through (pickTierCandidate), as conversation_new does for the main chat's computer. Switching profiles therefore
// moves the task with it, and a tier's candidates stand in for one another when one cannot start.
//
// A tier and the task's own launcher / model / effort (its task.<id> model record) are exclusive: saving a tier
// clears the record, a body or tool call may not give both, and setting a launcher, model or effort replaces the tier.
// Should a record still be there (Model settings writes it directly), the tier decides. The task's own permission mode
// still wins over the tier's, as it does over Main chat's.

// taskTierBinding is what tier runs on now when a task's own conversation starts on machine: the picked candidate's
// launcher, model, effort and permission mode. Unknown tiers fail with the profile's tier list (err_tier_not_found).
func (s *Service) taskTierBinding(ctx context.Context, tier, machine string) (ModelBinding, error) {
	pick, err := s.pickTierCandidate(ctx, tier, tierFacts{Machine: machine})
	if err != nil {
		return ModelBinding{}, err
	}
	c := pick.Tier.first()
	return ModelBinding{Provider: launcherProvider(c.Launcher), Model: c.Model, Effort: c.Effort, PermissionMode: c.PermissionMode}, nil
}

// taskBinding is what t's own conversation runs on: its tier's pick when it names one, else its model record over
// Main chat's.
func (s *Service) taskBinding(ctx context.Context, t Task, machine string) (ModelBinding, error) {
	if t.Tier != "" {
		return s.taskTierBinding(ctx, t.Tier, machine)
	}
	return s.resolveModel(ctx, "task."+t.ID)
}

// patchTaskTier applies a task body's tier to t and says whether it changed: "tier" sets it ("" clears it) and may
// come only with an empty launcher, model and effort; a body that sets any of those without a tier replaces it.
func patchTaskTier(t *Task, raw map[string]json.RawMessage) (bool, error) {
	pins := false
	for _, key := range []string{"launcher", "model", "effort"} {
		var text string
		if v, ok := raw[key]; ok && json.Unmarshal(v, &text) == nil && strings.TrimSpace(text) != "" {
			pins = true
		}
	}
	before := t.Tier
	if v, ok := raw["tier"]; ok {
		var tier string
		if err := json.Unmarshal(v, &tier); err != nil {
			return false, err
		}
		t.Tier = strings.TrimSpace(tier)
		if t.Tier != "" && pins {
			return false, i18n.Err("assistant-schedule.tier_with_model")
		}
	} else if pins {
		t.Tier = ""
	}
	return t.Tier != before, nil
}
