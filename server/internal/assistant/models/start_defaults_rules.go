package models

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/startdefaults"
)

// StartDefaults is what one policy rule gives a task start.
type StartDefaults struct {
	// By says who wrote the policy (an extension's id, or owner), for the task's why and the logs.
	By string
	// Presets: the Agent presets (model profile tiers) to try. The highest priority with a usable candidate wins;
	// within it the first one the task's computer can start now wins, or one of them by weight when weights differ.
	// A preset that cannot be read, whose launcher the computer lacks or whose launcher is at its usage limit is
	// passed over. None: keep the start's own launcher and model.
	Presets []PresetChoice
	// Effort: applied when the caller gave none and the caller's own tier has none either.
	Effort string
	// Ultracode: applied only to a Claude Code start whose caller did not say.
	Ultracode *bool
	// AgyMode: Antigravity execution mode ("boost", "goal", "teamwork", or "swarm"), applied only to an Antigravity (agy)
	// start whose caller did not specify agy_mode, subject to safety guardrails (origin:inbox, guest, read-only/light).
	AgyMode string
	// Goal asks for the goal from done_when after the first message; GoalOff asks for none, not even the Codex
	// default; "" leaves it to the default. Only new Claude Code and Codex starts take a goal.
	Goal string
	// PlanFirst asks for the self-planning constraint in the task's prompt, for a launcher whose model does not act
	// on a thinking-effort setting (the prompt is then the only lever).
	PlanFirst bool
}

// PresetChoice is one preset of StartDefaults: its name is a model profile tier, Priority orders the usable ones
// (larger wins; omitted is 0) and Weight shares starts within the highest-priority usable group (0 counts as 1).
type PresetChoice struct {
	Name     string
	Priority int
	Weight   int
}

// StartFacts is what a rule is matched against: only the kind of work, never the task's words.
type StartFacts struct {
	Machine, Role string
	Readonly      bool
	// Supervisor: the class of the conversation that follows the task up, as the dispatch policy names classes (main,
	// leader, background_supervisor, scheduled, other); "" when no conversation does.
	Supervisor string
	// DoneWhen: how many acceptance criteria the task has (the criteria themselves stay in the task).
	DoneWhen int
	// Origin: restricted conversation origin (e.g. conversationhistory.OriginInbox) when known or fail-closed on store failure.
	Origin string
	// Guest: true when the task originates from or is supervised by a guest conversation (or store failure).
	Guest bool
	// Workload: optional placement workload class ("light", "standard", "heavy", or "").
	Workload string
	// Permission: task permission mode (e.g. "plan") used by read-only safety guardrails.
	Permission string
	// WorkMode: optional task brief work mode ("execute", "research", "coordinate", or "").
	WorkMode string
	// Direction: authoritative direction ID above the task (from directionForTodo or active leader), "" when none.
	Direction string
	// Project: authoritative KB project slug (explicit task/todo project, else direction's), "" when none.
	// TaskType is the saved task_plan classification; "" means it was not supplied, not explicit "unknown".
	Project, TaskType string
}

// StartDefaultsOf converts the matched policy value into the task-facing result.
func StartDefaultsOf(start startdefaults.Start) StartDefaults {
	d := StartDefaults{By: start.Author(), Effort: start.Effort(), Ultracode: start.Ultracode(), AgyMode: start.AgyMode(), Goal: start.Goal(), PlanFirst: start.PlanFirst()}
	start.Presets(func(name string, priority, weight int) {
		d.Presets = append(d.Presets, PresetChoice{Name: name, Priority: priority, Weight: weight})
	})
	return d
}

// FitStartDefaults is what p gives a task with these facts.
func FitStartDefaults(p startdefaults.Policy, f StartFacts) (startdefaults.Start, bool) {
	return p.Fit(f.Supervisor, f.Role, f.Readonly, f.Direction, f.Project, f.TaskType)
}

// skippedPreset is one candidate a rule passed over, with its name and reason kept apart, so a structured reader
// (the preview) never has to split them back out of a display string — a legal name may itself contain ": ".
type skippedPreset struct {
	Name   string
	Reason string
}

// joinSkipped renders the skipped presets for a task's why: "name: reason", in the order they were passed over.
func joinSkipped(skipped []skippedPreset) string {
	parts := make([]string, 0, len(skipped))
	for _, s := range skipped {
		parts = append(parts, s.Name+": "+s.Reason)
	}
	return strings.Join(parts, "; ")
}

// usablePresets splits the choices into those the source says can start now, in their stated order with weight 0
// read as 1, and the reasons the rest were passed over. An empty or unreadable source leaves nothing usable.
func usablePresets(choices []PresetChoice, source map[string]Candidate) (usable []PresetChoice, skipped []skippedPreset) {
	for _, c := range choices {
		if c.Name == "" {
			continue
		}
		cand, ok := source[c.Name]
		if !ok {
			skipped = append(skipped, skippedPreset{Name: c.Name, Reason: "unknown preset"})
			continue
		}
		if !cand.Available {
			skipped = append(skipped, skippedPreset{Name: c.Name, Reason: cand.Reason})
			continue
		}
		usable = append(usable, PresetChoice{Name: c.Name, Priority: c.Priority, Weight: max(c.Weight, 1)})
	}
	return usable, skipped
}

// topPriorityGroup is the usable presets of the highest priority that has any, order and weights kept.
func topPriorityGroup(usable []PresetChoice) []PresetChoice {
	priorities := make([]int, len(usable))
	for i, c := range usable {
		priorities[i] = c.Priority
	}
	idxs := startdefaults.TopPriorityIndices(priorities)
	if len(idxs) == 0 {
		return nil
	}
	group := make([]PresetChoice, len(idxs))
	for i, idx := range idxs {
		group[i] = usable[idx]
	}
	return group
}

// weightedPreset picks one of the usable presets of the winning priority group.
func weightedPreset(roll func(int) int, usable []PresetChoice) PresetChoice {
	priorities := make([]int, len(usable))
	weights := make([]int, len(usable))
	for i, c := range usable {
		priorities[i], weights[i] = c.Priority, c.Weight
	}
	idx := startdefaults.PickWeightedIndex(roll, priorities, weights)
	if idx < 0 {
		return PresetChoice{}
	}
	return usable[idx]
}

// ChoosePreset picks among the usable presets: the highest priority with at least one usable wins, and within it the
// first usable one, or one of the weighted ones. It reads and writes nothing of the task, so a preview shares it.
func ChoosePreset(ctx context.Context, source CandidateSource, machine string, choices []PresetChoice, roll func(int) int) (name, note string, found bool) {
	candidates, err := source.StartCandidates(ctx, machine, requestedStartCandidateNames(choices))
	if err != nil {
		return "", "", false
	}
	usable, skipped := usablePresets(choices, candidates)
	if len(usable) == 0 {
		return "", joinSkipped(skipped), false
	}
	pick := weightedPreset(roll, usable)
	note = "preset " + pick.Name
	if len(skipped) > 0 {
		note += " (passed over: " + joinSkipped(skipped) + ")"
	}
	return pick.Name, note, true
}
