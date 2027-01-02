package models

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/startdefaults"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// PreviewResolve runs the same resolve -> machine fit -> speed validation as a plan edit, without starting anything.
type PreviewResolve func(context.Context, StartPick) (assistantwire.ResolvedLaunchWire, StartAgent, map[string]any, error)

// PreviewStartDefaults answers the preview body. An empty policy, or no fitting rule, reports matched=false,
// which is exactly the no-policy start (the Codex default goal still applies). The illustrative start goes through the
// same read-only resolve -> machine fit -> speed validation as a plan edit, so goal, effort and ultracode follow the
// fitted agent. It performs only reads; the nonzero status accompanies an error and is otherwise zero.
func (c *Component) PreviewStartDefaults(ctx context.Context, policy startdefaults.Policy, facts StartFacts, caller StartPick, candidates CandidateSource, roll func(int) int, inboxOrigin string, resolve PreviewResolve) (map[string]any, int, error) {
	start, matched := FitStartDefaults(policy, facts)
	d := StartDefaultsOf(start)
	out := map[string]any{"matched": matched}
	if by := policy.Author(); by != "" {
		out["by"] = by
	}

	// Resolve candidates first: the sampled pick's launcher decides the agent a start would actually run, so the
	// extras below are computed for that agent, not for an assumed one.
	callerNamedLaunch := strings.TrimSpace(caller.Launcher) != "" || strings.TrimSpace(caller.Model) != "" || strings.TrimSpace(caller.Tier) != ""
	var source map[string]Candidate
	var usable []PresetChoice
	var skipped []skippedPreset
	sampled := ""
	if matched && !callerNamedLaunch && len(d.Presets) > 0 {
		if candidates == nil {
			candidates = c
		}
		src, err := candidates.StartCandidates(ctx, facts.Machine, requestedStartCandidateNames(d.Presets))
		if err != nil {
			out["candidates_error"] = err.Error()
		} else {
			source = src
			usable, skipped = usablePresets(d.Presets, source)
			if len(usable) > 0 {
				sampled = weightedPreset(roll, usable).Name
			}
		}
	}

	// Mirror applyStartPreset before the real resolve: a matched rule clears blank caller launch fields even when it
	// offers only extras. With no matching rule the raw caller fields stay, exactly as startTaskAgent leaves them.
	rawEffort := caller.Effort
	preview := caller
	preview.Permission = facts.Permission
	if matched && !callerNamedLaunch {
		preview.Launcher, preview.Model, preview.Tier = "", "", ""
		rawEffort = strings.TrimSpace(caller.Effort)
		if sampled != "" {
			preview.Tier = sampled
		}
	}
	_, ok := c.machineByName(ctx, facts.Machine)
	if !ok {
		return nil, http.StatusNotFound, ErrUnknownMachine
	}
	resolved, fit, params, err := resolve(ctx, preview)
	if err != nil {
		return nil, PreviewErrorStatus(err), err
	}
	if !facts.Readonly && strings.EqualFold(strings.TrimSpace(resolved.Capability), "readonly") {
		facts.Readonly = true
	}
	if facts.Permission == "" && !facts.Readonly {
		if resolved.EffectiveLegacyMode() == "plan" && fit.SupportsPermissionMode("plan") {
			facts.Permission = "plan"
		}
	}
	agent := fit.Agent
	if vocab := previewEffortVocab(agent); rawEffort != "" && !slices.Contains(vocab, rawEffort) {
		return nil, http.StatusBadRequest, i18n.ErrEnglish("assistant-start_defaults_preview.field_one_of", i18n.Args{
			"field": i18n.Verbatim("caller.effort"), "values": i18n.Verbatim(strings.Join(vocab, ", ")),
		})
	}

	// The goal follows startGoalSource for that agent, with or without a fitting rule. A built-in Codex default is
	// omitted where the real start already knows the launcher cannot accept one; a rule's explicit goal still applies.
	goal, byDefault := startdefaults.GoalSource(d.Goal, matched, agent, false, facts.DoneWhen)
	if byDefault {
		if current, ok := c.machineByName(ctx, facts.Machine); ok && DefaultGoalRefusedOn(current, params, fit) {
			goal = false
		}
	}
	if goal {
		if byDefault {
			out["goal_by_default"] = true
		} else {
			out["goal"] = d.Goal
		}
	}
	if !matched {
		return out, http.StatusOK, nil
	}
	out["rule_index"], out["applies_when"] = start.Rule(), start.AppliesWhen()
	if d.PlanFirst {
		out["plan_first"] = true
	}

	// Caller values win, but only where the policy actually offers something it could apply on this agent: a caller
	// launcher, model or tier leaves no room for a preset only when the rule names candidates; the caller's effort (or
	// its tier's effort) wins only over an effort the rule could set on Claude Code; an explicit ultracode wins only
	// over a rule that would turn it on (applyStartExtras never acts on a policy's false).
	callerWins := []string{}
	tierEffort := false
	if strings.TrimSpace(caller.Tier) != "" {
		if pick, err := c.PickTierCandidate(ctx, caller.Tier, TierFacts{Machine: facts.Machine}); err == nil && pick.Tier.Effort != "" {
			tierEffort = true
		}
	}
	if d.Effort != "" && agent == "claude" && (strings.TrimSpace(caller.Effort) != "" || tierEffort) {
		callerWins = append(callerWins, "effort")
	}
	if d.Ultracode != nil && *d.Ultracode && agent == "claude" && caller.Ultracode != nil {
		callerWins = append(callerWins, "ultracode")
	}
	effAgyMode, agyIgnored := startdefaults.ResolveAgyMode(d.AgyMode, facts.Guest, facts.Origin, inboxOrigin, agent, facts.Readonly, facts.Permission, facts.WorkMode, facts.Workload)
	if effAgyMode != "" && caller.AgyMode != nil {
		callerWins = append(callerWins, "agy_mode")
	}
	if callerNamedLaunch && len(d.Presets) > 0 {
		out["preset_blocked_by_caller"] = true
	}

	if !callerNamedLaunch && len(d.Presets) > 0 && source != nil {
		// The winning group's candidates, each with the agent its own launcher runs, so a mixed-agent group is legible
		// per candidate rather than forced under one assumed agent.
		rows := make([]map[string]any, 0, len(usable))
		for _, choice := range topPriorityGroup(usable) {
			rowAgent := source[choice.Name].Agent
			if choice.Name == sampled {
				rowAgent = agent // the full fit, including fallback, is authoritative for the illustrative start
			}
			rows = append(rows, map[string]any{
				"name": choice.Name, "priority": choice.Priority, "weight": choice.Weight,
				"launcher": source[choice.Name].Launcher, "agent": rowAgent,
			})
		}
		out["usable"] = rows
		if len(skipped) > 0 {
			passed := make([]map[string]any, 0, len(skipped))
			for _, sk := range skipped {
				passed = append(passed, map[string]any{"name": sk.Name, "reason": sk.Reason})
			}
			out["passed_over"] = passed
		}
		if sampled != "" {
			// One illustrative pick, whose launcher is the agent the extras above were computed for; it is not a
			// promise of what a later start rolls.
			out["sample"] = sampled
			out["sample_agent"] = agent
		}
	}
	// Effort and ultracode reach Claude Code only (applyStartExtras); on any other agent the policy's values are not
	// applied, so the preview leaves them out rather than advertising a start that would not carry them.
	if agent == "claude" {
		if d.Effort != "" {
			out["effort"] = d.Effort
		}
		// Only a rule that turns ultracode on is applied (applyStartExtras never acts on a policy's false), so a false
		// is left out rather than shown as a value the start would send over the caller's own choice.
		if d.Ultracode != nil && *d.Ultracode {
			out["ultracode"] = true
		}
	}
	// agy_mode reaches Antigravity starts only and obeys the same safety guardrails as startTaskAgent.
	if effAgyMode != "" {
		out["agy_mode"] = effAgyMode
	} else if agyIgnored != "" {
		out["agy_mode_ignored_reason"] = agyIgnored
	}
	if len(callerWins) > 0 {
		out["caller_wins"] = callerWins
	}
	return out, http.StatusOK, nil
}

// previewEffortVocab is the effort levels the preview accepts from a caller on agent. A known agent keeps its own
// vocabulary (providerEffortVocab). An agent the hub cannot tell (no live launcher list and no last-seen metadata for
// that launcher) is not assumed to be Claude Code: a real start sends the caller's effort to such a launcher as given
// and the node makes the final capability check, so the preview accepts any level some task agent takes.
func previewEffortVocab(agent string) []string {
	if agent != "" {
		return ProviderEffortVocab("", agent)
	}
	return slices.DeleteFunc(slices.Clone(proto.EffortWords), func(e string) bool {
		return !slices.Contains(proto.EffortLevels, e) && !slices.Contains(proto.CodexEffortLevels, e)
	})
}
